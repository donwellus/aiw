package config

import (
	"strings"
	"testing"
)

const scopeModeBaseYAML = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`

func TestScopeModeDefaultOffWithoutWarning(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(scopeModeBaseYAML))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.Intake.ScopeMode != ScopeModeOff {
		t.Fatalf("scope_mode = %q, esperado off", cfg.Intake.ScopeMode)
	}
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "scope_mode") {
			t.Fatalf("default não deveria avisar scope_mode: %v", cfg.Warnings)
		}
	}
	if got := (IntakeConfig{}).ScopeModeValue(); got != ScopeModeOff {
		t.Fatalf("ScopeModeValue vazio = %q", got)
	}
}

func TestScopeModeAcceptsClassifyAndShortcut(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"classify", ScopeModeClassify},
		{"shortcut", ScopeModeShortcut},
		{"  CLASSIFY  ", ScopeModeClassify},
		{"  Shortcut ", ScopeModeShortcut},
	} {
		cfg, err := ParseBytes(t.TempDir(), []byte(scopeModeBaseYAML+"intake:\n  scope_mode: \""+strings.TrimSpace(tc.raw)+"\"\n"))
		if err != nil {
			t.Fatalf("ParseBytes(%q): %v", tc.raw, err)
		}
		if tc.raw != strings.TrimSpace(tc.raw) {
			cfg.Intake.ScopeMode = tc.raw
			if err := cfg.Normalize(); err != nil {
				t.Fatal(err)
			}
		}
		if cfg.Intake.ScopeMode != tc.want {
			t.Fatalf("scope_mode(%q) = %q, esperado %q", tc.raw, cfg.Intake.ScopeMode, tc.want)
		}
		for _, warning := range cfg.Warnings {
			if strings.Contains(warning, "scope_mode") {
				t.Fatalf("valor válido avisou: %v", cfg.Warnings)
			}
		}
	}
}

func TestScopeModeInvalidFallsBackOffWithWarning(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(scopeModeBaseYAML+"intake:\n  scope_mode: foo\n"))
	if err != nil {
		t.Fatalf("valor inválido não deveria falhar load: %v", err)
	}
	if cfg.Intake.ScopeMode != ScopeModeOff {
		t.Fatalf("scope_mode = %q, esperado off", cfg.Intake.ScopeMode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	want := `intake.scope_mode inválido "foo" (use off, classify ou shortcut); usando off`
	count := 0
	for _, warning := range cfg.Warnings {
		if warning == want {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("warnings = %v; esperado 1 ocorrência de %q", cfg.Warnings, want)
	}
	// Normalize é idempotente e não duplica o warning.
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	count = 0
	for _, warning := range cfg.Warnings {
		if warning == want {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("Normalize duplicou warning: %v", cfg.Warnings)
	}
}

func TestDefaultConfigYAMLIncludesScopeModeOff(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "scope_mode: off") {
		t.Fatal("DefaultConfigYAML sem scope_mode: off")
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes(DefaultConfigYAML): %v", err)
	}
	if cfg.Intake.ScopeMode != ScopeModeOff {
		t.Fatalf("scope_mode default = %q", cfg.Intake.ScopeMode)
	}
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "scope_mode") {
			t.Fatalf("DefaultConfigYAML gerou warning de escopo: %v", cfg.Warnings)
		}
	}
}
