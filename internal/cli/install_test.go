package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/worktree"
)

func TestInstallTargetsRegistry(t *testing.T) {
	registry := installTargets()
	if got := registry.Names(); !reflect.DeepEqual(got, []string{"claude", "opencode"}) {
		t.Fatalf("Names() = %v", got)
	}
}

func fakeClaudeVersion(t *testing.T, version string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"" + version + " (Claude Code)\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestInstallOpencodeFirstRunOutput(t *testing.T) {
	root := t.TempDir()
	out, err := executeRoot(t, "--root", root, "install", "opencode")
	if err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	want := "agente: " + filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md") + " (atualizado)\n" +
		"agente de pesquisa: " + filepath.Join(root, ".opencode", "agents", "aiw-research.md") + " (atualizado)\n" +
		"instruções: " + filepath.Join(root, ".opencode", "aiw-agents.md") + " (atualizado)\n" +
		"config: " + filepath.Join(root, "opencode.jsonc") + " (criado/atualizado)\n" +
		"coordinator instalado\n" +
		"commite .opencode/agents/aiw-coordinator.md, .opencode/agents/aiw-research.md, .opencode/aiw-agents.md e opencode.jsonc no repositório\n"
	if out != want {
		t.Fatalf("saída divergente\n--- got ---\n%s--- want ---\n%s", out, want)
	}
	for _, path := range []string{
		filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md"),
		filepath.Join(root, ".opencode", "agents", "aiw-research.md"),
		filepath.Join(root, ".opencode", "aiw-agents.md"),
		filepath.Join(root, "opencode.jsonc"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("asset ausente %s: %v", path, err)
		}
	}
	agent, err := os.ReadFile(filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agent), "<!-- aiw-coordinator: v19 -->") {
		t.Fatal("marcador v19 ausente no agente")
	}
}

func TestInstallOpencodeIdempotent(t *testing.T) {
	root := t.TempDir()
	if out, err := executeRoot(t, "--root", root, "install", "opencode"); err != nil {
		t.Fatalf("primeira execução: %v\n%s", err, out)
	}
	paths := []string{
		filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md"),
		filepath.Join(root, ".opencode", "agents", "aiw-research.md"),
		filepath.Join(root, ".opencode", "aiw-agents.md"),
		filepath.Join(root, "opencode.jsonc"),
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	out, err := executeRoot(t, "--root", root, "install", "opencode")
	if err != nil {
		t.Fatalf("segunda execução: %v\n%s", err, out)
	}
	want := "agente: " + paths[0] + " (já estava atualizado)\n" +
		"agente de pesquisa: " + paths[1] + " (já estava atualizado)\n" +
		"instruções: " + paths[2] + " (já estava atualizado)\n" +
		"config: " + paths[3] + " (preservado)\n" +
		"coordinator instalado\n" +
		"commite .opencode/agents/aiw-coordinator.md, .opencode/agents/aiw-research.md, .opencode/aiw-agents.md e opencode.jsonc no repositório\n"
	if out != want {
		t.Fatalf("saída idempotente divergente\n--- got ---\n%s--- want ---\n%s", out, want)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(old) {
			t.Fatalf("%s foi reescrito (mtime %v)", path, info.ModTime())
		}
	}
}

func TestInstallClaudeFirstRunOutput(t *testing.T) {
	fakeClaudeVersion(t, "2.1.300")
	root := t.TempDir()
	out, err := executeRoot(t, "--root", root, "install", "claude")
	if err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	want := "skill: " + filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md") + " (atualizado)\n" +
		"config: " + filepath.Join(root, ".claude", "settings.json") + " (criado/atualizado)\n" +
		"mcp: " + filepath.Join(root, ".mcp.json") + " (criado/atualizado)\n" +
		"coordinator instalado\n" +
		"commite .mcp.json, .claude/settings.json e .claude/skills/aiw-coordinator/SKILL.md no repositório\n"
	if out != want {
		t.Fatalf("saída divergente\n--- got ---\n%s--- want ---\n%s", out, want)
	}
}

func TestInstallClaudeIdempotentOutput(t *testing.T) {
	fakeClaudeVersion(t, "2.1.300")
	root := t.TempDir()
	if out, err := executeRoot(t, "--root", root, "install", "claude"); err != nil {
		t.Fatalf("primeira execução: %v\n%s", err, out)
	}
	out, err := executeRoot(t, "--root", root, "install", "claude")
	if err != nil {
		t.Fatalf("segunda execução: %v\n%s", err, out)
	}
	want := "skill: " + filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md") + " (já estava atualizado)\n" +
		"config: " + filepath.Join(root, ".claude", "settings.json") + " (preservado)\n" +
		"mcp: " + filepath.Join(root, ".mcp.json") + " (preservado)\n" +
		"coordinator instalado\n" +
		"commite .mcp.json, .claude/settings.json e .claude/skills/aiw-coordinator/SKILL.md no repositório\n"
	if out != want {
		t.Fatalf("saída idempotente divergente\n--- got ---\n%s--- want ---\n%s", out, want)
	}
}

func TestInstallClaudeGlobalOutput(t *testing.T) {
	fakeClaudeVersion(t, "2.1.300")
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	out, err := executeRoot(t, "--root", root, "install", "--global", "claude")
	if err != nil {
		t.Fatalf("install global falhou: %v\n%s", err, out)
	}
	want := "skill: " + filepath.Join(home, ".claude", "skills", "aiw-coordinator", "SKILL.md") + " (atualizado)\n" +
		"config: " + filepath.Join(home, ".claude", "settings.json") + " (criado/atualizado)\n" +
		"coordinator instalado\n"
	if out != want {
		t.Fatalf("saída global divergente\n--- got ---\n%s--- want ---\n%s", out, want)
	}
	if strings.Contains(out, "commite") {
		t.Fatalf("modo global não deve sugerir commit: %s", out)
	}
	if _, err := os.Stat(filepath.Join(root, ".mcp.json")); !os.IsNotExist(err) {
		t.Fatalf(".mcp.json não deveria existir: %v", err)
	}
}

func TestInstallClientValidation(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "sem client", args: []string{"--root", root, "install"}, want: []string{"informe um client", "disponíveis: claude, opencode"}},
		{name: "muitos clients", args: []string{"--root", root, "install", "opencode", "extra"}, want: []string{"informe apenas um client", "disponíveis: claude, opencode"}},
		{name: "client desconhecido", args: []string{"--root", root, "install", "cursor"}, want: []string{`client "cursor" desconhecido`, "disponíveis: claude, opencode"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := executeRoot(t, tt.args...)
			if err == nil {
				t.Fatalf("install deveria falhar\n%s", out)
			}
			for _, fragment := range tt.want {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("erro %q não contém %q", err.Error(), fragment)
				}
			}
		})
	}
}

func TestInstallRootFromOtherDirectory(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	t.Chdir(other)
	out, err := executeRoot(t, "--root", root, "install", "opencode")
	if err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, "opencode.jsonc")); err != nil {
		t.Fatalf("config não foi para --root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, ".opencode")); !os.IsNotExist(err) {
		t.Fatalf("install não deveria escrever no cwd: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "opencode.jsonc")); !os.IsNotExist(err) {
		t.Fatalf("config não deveria ir para o cwd: %v", err)
	}
}

func TestInstallRootInsideAIWWorktree(t *testing.T) {
	repo := newMainRepo(t, t.TempDir())
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "install-root", "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", wt.Path, "install", "opencode")
	if err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, ".opencode", "agents", "aiw-coordinator.md")); err != nil {
		t.Fatalf("asset ausente na worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".opencode")); !os.IsNotExist(err) {
		t.Fatalf("install não deveria usar a raiz canônica: %v", err)
	}
}

func TestInstallGlobalIgnoresRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	out, err := executeRoot(t, "--root", root, "install", "--global", "opencode")
	if err != nil {
		t.Fatalf("install global falhou: %v\n%s", err, out)
	}
	base := filepath.Join(home, ".config", "opencode")
	for _, path := range []string{
		filepath.Join(base, "agents", "aiw-coordinator.md"),
		filepath.Join(base, "aiw-agents.md"),
		filepath.Join(base, "opencode.jsonc"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("asset global ausente %s: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".opencode")); !os.IsNotExist(err) {
		t.Fatalf("--global deveria ignorar --root: %v", err)
	}
	if strings.Contains(out, "commite") {
		t.Fatalf("modo global não deve sugerir commit: %s", out)
	}
	config, err := os.ReadFile(filepath.Join(base, "opencode.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), `"aiw-agents.md"`) {
		t.Fatalf("config global sem referência relativa: %s", config)
	}
}

func TestInstallPreservesDivergentConfigWithoutForce(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "opencode.jsonc")
	if err := os.WriteFile(configPath, []byte(`{"custom":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "install", "opencode")
	if err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	if !strings.Contains(out, "opencode.jsonc existente preservado; use --force para substituir") {
		t.Fatalf("saída sem orientação de --force: %s", out)
	}
	if !strings.Contains(out, "(preservado)") {
		t.Fatalf("saída sem estado preservado: %s", out)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"custom":true}` {
		t.Fatalf("config foi alterada: %s", data)
	}
}

func TestInstallRejectsDivergentAgentWithoutForce(t *testing.T) {
	root := t.TempDir()
	agentPath := filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md")
	if err := os.MkdirAll(filepath.Dir(agentPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentPath, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := executeRoot(t, "--root", root, "install", "opencode")
	if err == nil {
		t.Fatal("install deveria falhar sem --force")
	}
	if !strings.Contains(err.Error(), agentPath) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("erro sem path/--force: %v", err)
	}
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "custom" {
		t.Fatalf("agente foi alterado sem --force: %s", data)
	}
}

func TestInstallForceReplacesDivergentFiles(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, ".opencode", "agents", "aiw-coordinator.md"),
		filepath.Join(root, ".opencode", "agents", "aiw-research.md"),
		filepath.Join(root, ".opencode", "aiw-agents.md"),
		filepath.Join(root, "opencode.jsonc"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("sentinel"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := executeRoot(t, "--root", root, "install", "--force", "opencode")
	if err != nil {
		t.Fatalf("install --force falhou: %v\n%s", err, out)
	}
	agent, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agent), "<!-- aiw-coordinator: v19 -->") {
		t.Fatal("agente não foi substituído com --force")
	}
	for _, path := range paths[1:] {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) == "sentinel" {
			t.Fatalf("%s não foi substituído com --force", path)
		}
	}
}

func TestInstallIsolation(t *testing.T) {
	t.Run("config existente", func(t *testing.T) {
		root := t.TempDir()
		configPath := filepath.Join(root, ".aiw", "config.yaml")
		if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
			t.Fatal(err)
		}
		sentinel := []byte("engines: [\n")
		if err := os.WriteFile(configPath, sentinel, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(name+" sentinel"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshotTree(t, filepath.Join(root, ".aiw"))
		if out, err := executeRoot(t, "--root", root, "install", "opencode"); err != nil {
			t.Fatalf("install falhou com config inválida: %v\n%s", err, out)
		}
		after := snapshotTree(t, filepath.Join(root, ".aiw"))
		if !reflect.DeepEqual(before, after) {
			t.Fatalf(".aiw mudou\nantes: %v\ndepois: %v", before, after)
		}
		if _, ok := after["daemon.json"]; ok {
			t.Fatal("daemon.json não deveria existir")
		}
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(data, sentinel) {
			t.Fatalf(".aiw/config.yaml alterado: %s", data)
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			data, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != name+" sentinel" {
				t.Fatalf("%s alterado: %s", name, data)
			}
		}
	})

	t.Run("sem .aiw", func(t *testing.T) {
		root := t.TempDir()
		if out, err := executeRoot(t, "--root", root, "install", "opencode"); err != nil {
			t.Fatalf("install falhou sem .aiw: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(root, ".aiw")); !os.IsNotExist(err) {
			t.Fatalf(".aiw não deveria ser criado: %v", err)
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
				t.Fatalf("%s não deveria ser criado: %v", name, err)
			}
		}
	})
}

func TestInstallOpencodeConfigContent(t *testing.T) {
	root := t.TempDir()
	if out, err := executeRoot(t, "--root", root, "install", "opencode"); err != nil {
		t.Fatalf("install falhou: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(root, "opencode.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("opencode.jsonc não é JSON válido: %v", err)
	}
	if parsed["$schema"] != "https://opencode.ai/config.json" {
		t.Fatalf("$schema = %v", parsed["$schema"])
	}
	instructions, _ := parsed["instructions"].([]any)
	if !reflect.DeepEqual(instructions, []any{".opencode/aiw-agents.md"}) {
		t.Fatalf("instructions = %v", parsed["instructions"])
	}
	mcp, _ := parsed["mcp"].(map[string]any)
	servers, _ := mcp["servers"].(map[string]any)
	aiw, _ := servers["aiw"].(map[string]any)
	if aiw["type"] != "local" {
		t.Fatalf("mcp.servers.aiw.type = %v", aiw["type"])
	}
	if aiw["cwd"] != "." {
		t.Fatalf("mcp.servers.aiw.cwd = %v", aiw["cwd"])
	}
	command, _ := aiw["command"].([]any)
	if len(command) != 3 || command[1] != "mcp" || command[2] != "--allow-write" {
		t.Fatalf("mcp.servers.aiw.command = %v", aiw["command"])
	}
	agents, _ := parsed["agents"].(map[string]any)
	for _, name := range []string{"plan", "build"} {
		agent, _ := agents[name].(map[string]any)
		permissions, _ := agent["permissions"].([]any)
		if !hasPermission(permissions, "aiw_*", "deny") {
			t.Fatalf("%s: deny amplo aiw_* ausente", name)
		}
		for _, tool := range []string{"edit", "bash", "webfetch"} {
			if !hasPermission(permissions, tool, "allow") {
				t.Fatalf("%s: allow de %s ausente", name, tool)
			}
		}
	}
}

func TestInstallRemovedLegacyCommand(t *testing.T) {
	if _, _, err := NewRoot().Find([]string{"opencode"}); err == nil {
		t.Fatal("comando legado ainda registrado")
	}
	if _, _, err := NewRoot().Find([]string{"install"}); err != nil {
		t.Fatalf("comando install não registrado: %v", err)
	}
	help, err := executeRoot(t, "--help")
	if err != nil {
		t.Fatalf("help falhou: %v", err)
	}
	if !strings.Contains(help, "install") {
		t.Fatalf("help não lista install:\n%s", help)
	}
	if strings.Contains(help, "\n  opencode") {
		t.Fatalf("help não deveria listar o comando legado:\n%s", help)
	}
	installHelp, err := executeRoot(t, "install", "--help")
	if err != nil {
		t.Fatalf("help do install falhou: %v", err)
	}
	if !strings.Contains(installHelp, "install <client>") {
		t.Fatalf("help do install sem uso esperado:\n%s", installHelp)
	}
	for _, args := range [][]string{
		{"--root", t.TempDir(), "opencode"},
		{"--root", t.TempDir(), "opencode", "install"},
	} {
		_, err := executeRoot(t, args...)
		if err == nil {
			t.Fatalf("variante legada %v deveria falhar", args)
		}
		if !strings.Contains(err.Error(), "unknown command") || !strings.Contains(err.Error(), "opencode") {
			t.Fatalf("erro inesperado para %v: %v", args, err)
		}
	}
}

func hasPermission(permissions []any, action, effect string) bool {
	for _, raw := range permissions {
		rule, _ := raw.(map[string]any)
		if rule["action"] == action && rule["effect"] == effect {
			return true
		}
	}
	return false
}

func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snapshot[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
