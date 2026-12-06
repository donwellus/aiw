package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallCreatesAgentAndConfig(t *testing.T) {
	root := t.TempDir()
	result, err := Install(InstallOptions{Root: root, Binary: "/usr/local/bin/aiw"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.AgentChanged || !result.ConfigChanged {
		t.Fatalf("result = %+v", result)
	}
	if !result.InstructionsChanged {
		t.Fatalf("instructions não criadas: %+v", result)
	}
	instructions, err := os.ReadFile(result.InstructionsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(instructions, agentsInstructionsTemplate) {
		t.Fatal("instruções instaladas divergem do template")
	}
	agent, err := os.ReadFile(result.AgentPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agent), "<!-- aiw-coordinator: v"+CoordinatorVersion+" -->") {
		t.Fatal("marcador de versão ausente")
	}
	config, err := os.ReadFile(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "/usr/local/bin/aiw") {
		t.Fatalf("config sem binário: %s", config)
	}
	if !strings.Contains(string(config), `".opencode/aiw-agents.md"`) {
		t.Fatalf("config sem instructions: %s", config)
	}
	var parsed map[string]any
	if err := json.Unmarshal(config, &parsed); err != nil {
		t.Fatalf("config não é JSON válido: %v", err)
	}
	if _, ok := parsed["agents"]; !ok {
		t.Fatalf("config sem agents: %s", config)
	}
	status, err := Inspect(root)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Installed || !status.Current || status.Version != CoordinatorVersion {
		t.Fatalf("status = %+v", status)
	}
}

func TestInstallDoesNotOverwriteCustomAgentWithoutForce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(InstallOptions{Root: root, Binary: "aiw"}); err == nil {
		t.Fatal("instalação deveria falhar sem --force")
	}
	if _, err := Install(InstallOptions{Root: root, Binary: "aiw", Force: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "custom" {
		t.Fatal("agente customizado não foi substituído com --force")
	}
}

func TestInstallPreservesExistingConfigWithoutForce(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "opencode.jsonc")
	if err := os.WriteFile(configPath, []byte(`{"custom":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Install(InstallOptions{Root: root, Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.ConfigSkipped || result.ConfigChanged {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"custom":true}` {
		t.Fatalf("config alterada: %s", data)
	}
}

func TestInstallGlobalUsesHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	result, err := Install(InstallOptions{Global: true, Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	wantBase := filepath.Join(home, ".config", "opencode")
	if result.AgentPath != filepath.Join(wantBase, "agents", "aiw-coordinator.md") {
		t.Fatalf("agent = %s", result.AgentPath)
	}
	if result.ConfigPath != filepath.Join(wantBase, "opencode.jsonc") {
		t.Fatalf("config = %s", result.ConfigPath)
	}
	if result.InstructionsPath != filepath.Join(wantBase, "aiw-agents.md") {
		t.Fatalf("instructions = %s", result.InstructionsPath)
	}
	config, err := os.ReadFile(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), `"aiw-agents.md"`) {
		t.Fatalf("config global sem referência relativa: %s", config)
	}
	if strings.Contains(string(config), ".opencode/aiw-agents.md") {
		t.Fatalf("config global não deveria usar .opencode: %s", config)
	}
}

func TestInstallPreservesExistingInstructionsWithoutForce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".opencode", "aiw-agents.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(InstallOptions{Root: root, Binary: "aiw"}); err == nil {
		t.Fatal("instalação deveria falhar sem --force")
	}
	if _, err := Install(InstallOptions{Root: root, Binary: "aiw", Force: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, agentsInstructionsTemplate) {
		t.Fatal("instruções customizadas não foram substituídas com --force")
	}
}

func TestInstallOnlyCreatesCoordinatorAgent(t *testing.T) {
	root := t.TempDir()
	if _, err := Install(InstallOptions{Root: root, Binary: "aiw"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".opencode", "agents"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "aiw-coordinator.md" {
		t.Fatalf("agents = %v", entries)
	}
	instructions := filepath.Join(root, ".opencode", "aiw-agents.md")
	if _, err := os.Stat(instructions); err != nil {
		t.Fatalf("aiw-agents.md ausente fora de agents/: %v", err)
	}
}
