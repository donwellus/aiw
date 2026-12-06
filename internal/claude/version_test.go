package claude

import (
	"context"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/install"
)

func TestVersionWarningsBoundaries(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		contains []string
		absent   []string
	}{
		{name: "antigo", output: "2.1.251 (Claude Code)", contains: []string{"2.1.277", "2.1.281", "AGENTS.md", "skills", "MCP", "permissions.ask"}},
		{name: "provedor restrito", output: "2.1.279 (Claude Code)", contains: []string{"2.1.281", "AGENTS.md"}},
		{name: "atual", output: "2.1.300 (Claude Code)", absent: []string{"aviso:"}},
		{name: "semver no meio", output: "Claude Code version 2.1.300 (build abc)", absent: []string{"aviso:"}},
		{name: "não parseável", output: "sem versão", contains: []string{"não foi possível determinar", "2.1.277", "2.1.281", "skills", "MCP", "permissions.ask"}},
		{name: "vazio", output: "", contains: []string{"não foi possível determinar"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			warnings := versionWarnings(tt.output, nil)
			joined := strings.Join(warnings, "\n")
			for _, fragment := range tt.contains {
				if !strings.Contains(joined, fragment) {
					t.Fatalf("aviso %q sem %q", joined, fragment)
				}
			}
			for _, fragment := range tt.absent {
				if strings.Contains(joined, fragment) {
					t.Fatalf("aviso inesperado %q", joined)
				}
			}
		})
	}
}

func TestVersionWarningsBinaryMissing(t *testing.T) {
	warnings := versionWarnings("", &exec.Error{Name: "claude", Err: exec.ErrNotFound})
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v", warnings)
	}
	if !strings.Contains(warnings[0], "claude") || !strings.Contains(warnings[0], "PATH") {
		t.Fatalf("aviso = %q", warnings[0])
	}
	if !strings.Contains(warnings[0], "aviso:") {
		t.Fatalf("linha sem prefixo aviso: %q", warnings[0])
	}
}

func TestInstallNeverFailsOnVersionProbe(t *testing.T) {
	cases := []struct {
		name   string
		output string
		err    error
	}{
		{name: "2.1.251", output: "2.1.251 (Claude Code)"},
		{name: "2.1.279", output: "2.1.279 (Claude Code)"},
		{name: "2.1.300", output: "2.1.300 (Claude Code)"},
		{name: "não encontrado", err: &exec.Error{Name: "claude", Err: exec.ErrNotFound}},
		{name: "saída inválida", output: "???"},
		{name: "timeout", err: context.DeadlineExceeded},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			stubVersion(t, tt.output, tt.err)
			root := t.TempDir()
			result, err := NewTarget().Install(context.Background(), root, install.Options{})
			if err != nil {
				t.Fatalf("install não pode falhar por versão: %v", err)
			}
			if !strings.HasPrefix(result.Message, "coordinator instalado") {
				t.Fatalf("Message = %q", result.Message)
			}
			if tt.name == "2.1.251" {
				for _, fragment := range []string{"2.1.277", "2.1.281", "permissions.ask"} {
					if !strings.Contains(result.Message, fragment) {
						t.Fatalf("Message sem %q: %q", fragment, result.Message)
					}
				}
			}
			if tt.name == "2.1.279" {
				if !strings.Contains(result.Message, "2.1.281") {
					t.Fatalf("Message sem 2.1.281: %q", result.Message)
				}
				if strings.Contains(result.Message, "2.1.277+") {
					t.Fatalf("Message não deveria usar aviso genérico: %q", result.Message)
				}
			}
			if tt.name == "2.1.300" && strings.Contains(result.Message, "aviso:") {
				t.Fatalf("Message não deveria ter aviso de versão: %q", result.Message)
			}
			if tt.name == "não encontrado" {
				for _, fragment := range []string{"claude", "PATH"} {
					if !strings.Contains(result.Message, fragment) {
						t.Fatalf("Message sem %q: %q", fragment, result.Message)
					}
				}
			}
			if tt.name == "saída inválida" || tt.name == "timeout" {
				if !strings.Contains(result.Message, "não foi possível determinar") {
					t.Fatalf("Message sem aviso de versão indeterminada: %q", result.Message)
				}
			}
		})
	}
}

func TestVersionWarningsAreDeterministicLines(t *testing.T) {
	warnings := versionWarnings("2.1.251", nil)
	if !reflect.DeepEqual(warnings, []string{oldVersionWarning}) {
		t.Fatalf("warnings = %#v", warnings)
	}
}
