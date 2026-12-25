package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/install"
)

func mustFile(t *testing.T, result install.Result, kind install.FileKind) install.FileResult {
	t.Helper()
	file, ok := result.File(kind)
	if !ok {
		t.Fatalf("arquivo %s ausente no resultado: %+v", kind, result)
	}
	return file
}

func TestTargetName(t *testing.T) {
	if got := (Target{}).Name(); got != "opencode" {
		t.Fatalf("Name() = %q", got)
	}
}

func TestCoordinatorTemplatesMentionReviewers(t *testing.T) {
	for _, fragment := range []string{"delivery.reviewers", "delivery.reviewers_count", "delivery.reviewers_failed"} {
		if !strings.Contains(string(coordinatorTemplate), fragment) {
			t.Fatalf("template do coordinator não menciona %q", fragment)
		}
		if !strings.Contains(string(agentsInstructionsTemplate), fragment) {
			t.Fatalf("template aiw-agents não menciona %q", fragment)
		}
	}
}

func TestInstallCreatesAgentAndConfig(t *testing.T) {
	root := t.TempDir()
	result, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "/usr/local/bin/aiw"})
	if err != nil {
		t.Fatal(err)
	}
	agent := mustFile(t, result, install.FileAgent)
	research := mustFile(t, result, install.FileResearchAgent)
	instructions := mustFile(t, result, install.FileInstructions)
	config := mustFile(t, result, install.FileConfig)
	if !agent.Changed || !research.Changed || !instructions.Changed || !config.Changed {
		t.Fatalf("result = %+v", result)
	}
	if agent.Label != "agente" || research.Label != "agente de pesquisa" || instructions.Label != "instruções" || config.Label != "config" {
		t.Fatalf("rótulos inesperados: %+v", result.Files)
	}
	if result.AlreadyCurrent {
		t.Fatalf("AlreadyCurrent deveria ser false: %+v", result)
	}
	if result.Message != "coordinator instalado" {
		t.Fatalf("Message = %q", result.Message)
	}
	if !strings.Contains(result.Hint, "commite .opencode/agents/aiw-coordinator.md") {
		t.Fatalf("Hint = %q", result.Hint)
	}
	agentData, err := os.ReadFile(agent.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(agentData, coordinatorTemplate) {
		t.Fatal("agente instalado diverge do template")
	}
	if !strings.Contains(string(agentData), "<!-- aiw-coordinator: v"+CoordinatorVersion+" -->") {
		t.Fatal("marcador de versão ausente")
	}
	researchData, err := os.ReadFile(research.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(researchData, researchAgentTemplate) {
		t.Fatal("agente de pesquisa instalado diverge do template")
	}
	if !strings.Contains(string(researchData), "<!-- aiw-research: v"+ResearchVersion+" -->") {
		t.Fatal("marcador de versão do agente de pesquisa ausente")
	}
	instructionsData, err := os.ReadFile(instructions.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(instructionsData, agentsInstructionsTemplate) {
		t.Fatal("instruções instaladas divergem do template")
	}
	configData, err := os.ReadFile(config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configData), "/usr/local/bin/aiw") {
		t.Fatalf("config sem binário: %s", configData)
	}
	if !strings.Contains(string(configData), `".opencode/aiw-agents.md"`) {
		t.Fatalf("config sem instructions: %s", configData)
	}
	var parsed map[string]any
	if err := json.Unmarshal(configData, &parsed); err != nil {
		t.Fatalf("config não é JSON válido: %v", err)
	}
	if _, ok := parsed["agents"]; !ok {
		t.Fatalf("config sem agents: %s", configData)
	}
	status, err := (Target{}).Inspect(context.Background(), root, install.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Installed || !status.Current || status.Version != CoordinatorVersion {
		t.Fatalf("status = %+v", status)
	}
	if status.ExpectedVersion != CoordinatorVersion {
		t.Fatalf("ExpectedVersion = %q", status.ExpectedVersion)
	}
	if !status.Research.Installed || !status.Research.Current || status.Research.Version != ResearchVersion {
		t.Fatalf("research status = %+v", status.Research)
	}
	if status.Research.ExpectedVersion != ResearchVersion || status.Research.Path != filepath.Join(root, ".opencode", "agents", "aiw-research.md") {
		t.Fatalf("research status = %+v", status.Research)
	}
}

func TestInspectMissing(t *testing.T) {
	root := t.TempDir()
	status, err := (Target{}).Inspect(context.Background(), root, install.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if status.Installed || status.Current {
		t.Fatalf("status = %+v", status)
	}
	if status.ExpectedVersion != CoordinatorVersion {
		t.Fatalf("ExpectedVersion = %q", status.ExpectedVersion)
	}
	if status.Path != filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md") {
		t.Fatalf("Path = %q", status.Path)
	}
	if status.Research.Installed || status.Research.Current {
		t.Fatalf("research status = %+v", status.Research)
	}
	if status.Research.ExpectedVersion != ResearchVersion || status.Research.Path != filepath.Join(root, ".opencode", "agents", "aiw-research.md") {
		t.Fatalf("research status = %+v", status.Research)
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
	_, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"})
	if err == nil {
		t.Fatal("instalação deveria falhar sem --force")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("erro sem path/--force: %v", err)
	}
	if _, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw", Force: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, coordinatorTemplate) {
		t.Fatal("agente customizado não foi substituído com --force")
	}
}

func TestInstallPreservesExistingConfigWithoutForce(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "opencode.jsonc")
	if err := os.WriteFile(configPath, []byte(`{"custom":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	config := mustFile(t, result, install.FileConfig)
	if !config.Preserved || config.Changed {
		t.Fatalf("result = %+v", result)
	}
	if result.AlreadyCurrent {
		t.Fatalf("AlreadyCurrent deveria ser false: %+v", result)
	}
	if !strings.Contains(result.Message, "--force") {
		t.Fatalf("Message = %q", result.Message)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"custom":true}` {
		t.Fatalf("config alterada: %s", data)
	}
}

func TestInstallForceReplacesExistingConfig(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "opencode.jsonc")
	if err := os.WriteFile(configPath, []byte(`{"custom":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw", Force: true})
	if err != nil {
		t.Fatal(err)
	}
	config := mustFile(t, result, install.FileConfig)
	if !config.Changed || config.Preserved {
		t.Fatalf("config = %+v", config)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == `{"custom":true}` {
		t.Fatal("config não foi substituída com --force")
	}
}

func TestInstallGlobalUsesHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	result, err := (Target{}).Install(context.Background(), "/root/ignorado", install.Options{Global: true, Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	wantBase := filepath.Join(home, ".config", "opencode")
	if agent := mustFile(t, result, install.FileAgent); agent.Path != filepath.Join(wantBase, "agents", "aiw-coordinator.md") {
		t.Fatalf("agent = %s", agent.Path)
	}
	if research := mustFile(t, result, install.FileResearchAgent); research.Path != filepath.Join(wantBase, "agents", "aiw-research.md") {
		t.Fatalf("research agent = %s", research.Path)
	}
	config := mustFile(t, result, install.FileConfig)
	if config.Path != filepath.Join(wantBase, "opencode.jsonc") {
		t.Fatalf("config = %s", config.Path)
	}
	if instructions := mustFile(t, result, install.FileInstructions); instructions.Path != filepath.Join(wantBase, "aiw-agents.md") {
		t.Fatalf("instructions = %s", instructions.Path)
	}
	if result.Hint != "" {
		t.Fatalf("Hint global deveria ser vazio: %q", result.Hint)
	}
	configData, err := os.ReadFile(config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configData), `"aiw-agents.md"`) {
		t.Fatalf("config global sem referência relativa: %s", configData)
	}
	if strings.Contains(string(configData), ".opencode/aiw-agents.md") {
		t.Fatalf("config global não deveria usar .opencode: %s", configData)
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
	if _, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"}); err == nil {
		t.Fatal("instalação deveria falhar sem --force")
	}
	if _, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw", Force: true}); err != nil {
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

func TestInstallCreatesCoordinatorAndResearchAgents(t *testing.T) {
	root := t.TempDir()
	if _, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".opencode", "agents"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{"aiw-coordinator.md", "aiw-research.md"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("agents = %v, esperado %v", names, want)
	}
	instructions := filepath.Join(root, ".opencode", "aiw-agents.md")
	if _, err := os.Stat(instructions); err != nil {
		t.Fatalf("aiw-agents.md ausente fora de agents/: %v", err)
	}
}

func TestInstallDoesNotOverwriteCustomResearchAgentWithoutForce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".opencode", "agents", "aiw-research.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"})
	if err == nil {
		t.Fatal("instalação deveria falhar sem --force")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("erro sem path/--force: %v", err)
	}
	status, inspectErr := (Target{}).Inspect(context.Background(), root, install.Options{})
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if !status.Research.Installed || status.Research.Current || status.Research.Version != "" {
		t.Fatalf("research status = %+v", status.Research)
	}
	if _, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw", Force: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, researchAgentTemplate) {
		t.Fatal("agente de pesquisa customizado não foi substituído com --force")
	}
}

func TestInstallIdempotent(t *testing.T) {
	root := t.TempDir()
	first, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, kind := range []install.FileKind{install.FileAgent, install.FileResearchAgent, install.FileInstructions, install.FileConfig} {
		file := mustFile(t, first, kind)
		if err := os.Chtimes(file.Path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	second, err := (Target{}).Install(context.Background(), root, install.Options{Binary: "aiw"})
	if err != nil {
		t.Fatal(err)
	}
	if !second.AlreadyCurrent {
		t.Fatalf("AlreadyCurrent = false: %+v", second)
	}
	for _, kind := range []install.FileKind{install.FileAgent, install.FileResearchAgent, install.FileInstructions, install.FileConfig} {
		file := mustFile(t, second, kind)
		if file.Changed || file.Preserved {
			t.Fatalf("%s reescrito: %+v", kind, file)
		}
		info, err := os.Stat(file.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(old) {
			t.Fatalf("%s foi reescrito (mtime %v)", kind, info.ModTime())
		}
	}
}
