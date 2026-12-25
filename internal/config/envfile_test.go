package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const envFileConfigBase = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`

func TestConfigEnvFileOptionalAndNormalized(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(envFileConfigBase+"env_file: ./.aiw/env\n"))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.EnvFile != ".aiw/env" {
		t.Fatalf("EnvFile = %q", cfg.EnvFile)
	}
	if !cfg.EnvFileEnabled() {
		t.Fatal("EnvFileEnabled deveria ser true")
	}
	if got, want := cfg.ResolveEnvFilePath(), filepath.Join(cfg.Root, ".aiw/env"); got != want {
		t.Fatalf("ResolveEnvFilePath = %q, esperado %q", got, want)
	}

	// Ausente e vazio desligam o recurso.
	for _, doc := range []string{envFileConfigBase, envFileConfigBase + "env_file: \"\"\n", envFileConfigBase + "env_file: \"   \"\n"} {
		cfg, err := ParseBytes(t.TempDir(), []byte(doc))
		if err != nil {
			t.Fatalf("ParseBytes sem env_file: %v", err)
		}
		if cfg.EnvFile != "" || cfg.EnvFileEnabled() {
			t.Fatalf("EnvFile = %q enabled=%v; esperado desligado", cfg.EnvFile, cfg.EnvFileEnabled())
		}
		if snap, err := cfg.LoadEnvFile(); err != nil || snap != nil {
			t.Fatalf("LoadEnvFile desligado = %v, %v", snap, err)
		}
		if err := cfg.ValidateEnvFile(); err != nil {
			t.Fatalf("ValidateEnvFile desligado: %v", err)
		}
	}
}

func TestConfigEnvFilePathValidationDoesNotReadFile(t *testing.T) {
	for _, value := range []string{"/etc/env", "../fora", "a/../../fora"} {
		_, err := ParseBytes(t.TempDir(), []byte(envFileConfigBase+"env_file: "+value+"\n"))
		if err == nil {
			t.Fatalf("env_file %q deveria falhar", value)
		}
		if !strings.Contains(err.Error(), "env_file") {
			t.Fatalf("erro sem env_file: %v", err)
		}
	}
	// Caminho válido não exige que o arquivo exista no load da config.
	cfg, err := ParseBytes(t.TempDir(), []byte(envFileConfigBase+"env_file: .aiw/env\n"))
	if err != nil {
		t.Fatalf("ParseBytes não deveria ler o arquivo: %v", err)
	}
	if err := cfg.ValidateEnvFile(); err == nil {
		t.Fatal("ValidateEnvFile deveria falhar para arquivo ausente")
	}
	// Validate rejeita caminho inválido construído programaticamente.
	if err := (&Config{EnvFile: "../fora"}).Validate(); err == nil {
		t.Fatal("Validate deveria rejeitar escape mesmo sem Normalize")
	}
}

func TestConfigEnvFileUnknownKeys(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(envFileConfigBase+"env_file: .aiw/env\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "env_file") {
			t.Fatalf("env_file gerou warning: %v", cfg.Warnings)
		}
	}
	cfg, err = ParseBytes(t.TempDir(), []byte(envFileConfigBase+"env_fil: .aiw/env\n"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "env_fil") && strings.Contains(warning, "sugestão: env_file") {
			found = true
		}
	}
	if !found {
		t.Fatalf("env_fil deveria sugerir env_file: %v", cfg.Warnings)
	}
}

func TestConfigEnvFileLoadSnapshot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aiw", "env"), []byte("MINHA=valor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Root: root, EnvFile: ".aiw/env"}
	snap, err := cfg.LoadEnvFile()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := snap.Lookup("MINHA"); !ok || got != "valor" {
		t.Fatalf("Lookup = %q, %v", got, ok)
	}
}
