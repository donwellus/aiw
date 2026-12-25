package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLintCommandsDefaultsAndParse(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.LintCommands(); len(got) != 0 {
		t.Fatalf("Config nil LintCommands = %v", got)
	}
	cfg := mustLoadBody(t, minimalEngines+`codebase:
  path: ../app
`)
	if len(cfg.LintCommands()) != 0 {
		t.Fatalf("LintCommands sem campo = %v", cfg.LintCommands())
	}

	cfg = mustLoadBody(t, minimalEngines+`codebase:
  path: ../app
  lint_commands: ["golangci-lint run ./...", "ruff check ."]
`)
	want := []string{"golangci-lint run ./...", "ruff check ."}
	if !reflect.DeepEqual(cfg.LintCommands(), want) {
		t.Fatalf("LintCommands = %v, esperado %v", cfg.LintCommands(), want)
	}
}

func TestLintCommandsOnlyCodebaseIsNotAbsent(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`codebase:
  lint_commands: ["ruff check ."]
`)
	if hasWarning(cfg, "codebase ausente") {
		t.Fatalf("codebase só com lint_commands não deveria ser ausente: %v", cfg.Warnings)
	}
	if cfg.Codebase.Path != "." {
		t.Fatalf("codebase.path = %q, esperado .", cfg.Codebase.Path)
	}
	if hasWarning(cfg, "codebase.path ausente") == false {
		t.Fatalf("esperado warning de path ausente usando hint default: %v", cfg.Warnings)
	}
	if !reflect.DeepEqual(cfg.LintCommands(), []string{"ruff check ."}) {
		t.Fatalf("LintCommands = %v", cfg.LintCommands())
	}
}

func TestLintCommandsInvalidTypesRejected(t *testing.T) {
	for _, body := range []string{
		`lint_commands: "não-lista"`,
		`lint_commands: [1]`,
		`lint_commands: {a: b}`,
	} {
		t.Run(body, func(t *testing.T) {
			if _, err := loadBody(t, minimalEngines+"codebase:\n  "+body+"\n"); err == nil {
				t.Fatalf("YAML inválido aceito: %s", body)
			}
		})
	}
}

func TestDefaultConfigYAMLIncludesLintCommands(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "lint_commands: []") {
		t.Fatal("DefaultConfigYAML sem lint_commands: []")
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes(DefaultConfigYAML): %v", err)
	}
	if len(cfg.LintCommands()) != 0 {
		t.Fatalf("LintCommands default = %v", cfg.LintCommands())
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
}
