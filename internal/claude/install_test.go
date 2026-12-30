package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/install"
)

const noVersionWarning = "2.1.300 (Claude Code)"

func stubVersion(t *testing.T, output string, err error) {
	t.Helper()
	previous := versionCommand
	versionCommand = func(context.Context) (string, error) { return output, err }
	t.Cleanup(func() { versionCommand = previous })
}

func mustInstall(t *testing.T, root string, opts install.Options) install.Result {
	t.Helper()
	result, err := NewTarget().Install(context.Background(), root, opts)
	if err != nil {
		t.Fatalf("install falhou: %v", err)
	}
	return result
}

func findFileNames(t *testing.T, root string, names ...string) []string {
	t.Helper()
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	var found []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && wanted[info.Name()] {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSkillMentionsReviewers(t *testing.T) {
	rendered := renderSkill()
	for _, fragment := range []string{"delivery.reviewers", "delivery.reviewers_count", "delivery.reviewers_failed"} {
		if !strings.Contains(rendered, fragment) {
			t.Fatalf("skill do coordinator não menciona %q", fragment)
		}
	}
}

func TestNameAndInspect(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	target := NewTarget()
	if target.Name() != "claude" {
		t.Fatalf("Name() = %q", target.Name())
	}
	root := t.TempDir()
	status, err := target.Inspect(context.Background(), root, install.Options{})
	if err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md")
	if status.Path != skillPath {
		t.Fatalf("Path = %q", status.Path)
	}
	if status.Installed || status.Current {
		t.Fatalf("status inicial = %+v", status)
	}
	if status.ExpectedVersion != "10" {
		t.Fatalf("ExpectedVersion = %q", status.ExpectedVersion)
	}

	mustInstall(t, root, install.Options{})
	status, err = target.Inspect(context.Background(), root, install.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Installed || !status.Current {
		t.Fatalf("status após install = %+v", status)
	}
	if status.Version != "10" {
		t.Fatalf("Version = %q (sem o v)", status.Version)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	globalStatus, err := target.Inspect(context.Background(), root, install.Options{Global: true})
	if err != nil {
		t.Fatal(err)
	}
	wantGlobal := filepath.Join(home, ".claude", "skills", "aiw-coordinator", "SKILL.md")
	if globalStatus.Path != wantGlobal {
		t.Fatalf("Path global = %q", globalStatus.Path)
	}
	if globalStatus.Installed {
		t.Fatalf("skill global não deveria existir: %+v", globalStatus)
	}
}

func TestInstallCreatesFilesAndResult(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	result := mustInstall(t, root, install.Options{})

	skillPath := filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md")
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	mcpPath := filepath.Join(root, ".mcp.json")

	wantFiles := []install.FileResult{
		{Kind: install.FileInstructions, Label: "skill", Path: skillPath, Changed: true},
		{Kind: install.FileConfig, Label: "config", Path: settingsPath, Changed: true},
		{Kind: install.FileConfig, Label: "mcp", Path: mcpPath, Changed: true},
	}
	if !reflect.DeepEqual(result.Files, wantFiles) {
		t.Fatalf("Files = %+v", result.Files)
	}
	if result.AlreadyCurrent {
		t.Fatal("primeira execução não pode estar AlreadyCurrent")
	}
	if result.Message != "coordinator instalado" {
		t.Fatalf("Message = %q", result.Message)
	}
	wantHint := "commite .mcp.json, .claude/settings.json e .claude/skills/aiw-coordinator/SKILL.md no repositório"
	if result.Hint != wantHint {
		t.Fatalf("Hint = %q", result.Hint)
	}
	for _, path := range []string{skillPath, settingsPath, mcpPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("arquivo ausente %s: %v", path, err)
		}
	}
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "<!-- aiw-coordinator: v10 -->") {
		t.Fatal("marcador v10 ausente")
	}
	if !strings.Contains(string(skill), "name: aiw-coordinator") {
		t.Fatal("frontmatter da skill ausente")
	}
	if _, err := os.Stat(filepath.Join(root, ".claude", "agents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".claude/agents não deveria existir: %v", err)
	}
	if found := findFileNames(t, root, "aiw-plan", "aiw-build"); len(found) > 0 {
		t.Fatalf("arquivos customizados criados: %v", found)
	}
}

func TestInstallIdempotent(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	mustInstall(t, root, install.Options{})

	paths := []string{
		filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md"),
		filepath.Join(root, ".claude", "settings.json"),
		filepath.Join(root, ".mcp.json"),
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	result := mustInstall(t, root, install.Options{})
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(old) {
			t.Fatalf("%s foi reescrito (mtime %v)", path, info.ModTime())
		}
	}
	if !result.AlreadyCurrent {
		t.Fatalf("segunda execução deveria ser AlreadyCurrent: %+v", result)
	}
	if result.Files[0].Changed || result.Files[0].Preserved {
		t.Fatalf("skill = %+v", result.Files[0])
	}
	for _, index := range []int{1, 2} {
		if result.Files[index].Changed || !result.Files[index].Preserved {
			t.Fatalf("arquivo %d = %+v", index, result.Files[index])
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json.bak")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup não deveria existir: %v", err)
	}
}

func TestInstallForceReplacesOnlySkill(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	skillPath := filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"model":"x","permissions":{"deny":["Bash(rm:*)"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(root, ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{"outro":{"command":"x"}},"custom":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	mustInstall(t, root, install.Options{Force: true})
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "<!-- aiw-coordinator: v10 -->") {
		t.Fatal("skill não foi substituída com --force")
	}
	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), `"model": "x"`) || !strings.Contains(string(settings), "Bash(rm:*)") {
		t.Fatalf("settings perdeu conteúdo não gerenciado: %s", settings)
	}
	mcp, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mcp), `"outro"`) || !strings.Contains(string(mcp), `"custom": true`) {
		t.Fatalf(".mcp.json perdeu conteúdo não gerenciado: %s", mcp)
	}
}

func TestInstallDivergentSkillFailsBeforeWrites(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	skillPath := filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewTarget().Install(context.Background(), root, install.Options{})
	if err == nil {
		t.Fatal("install deveria falhar sem --force")
	}
	if !strings.Contains(err.Error(), skillPath) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("erro sem path/--force: %v", err)
	}
	for _, path := range []string{
		filepath.Join(root, ".claude", "settings.json"),
		filepath.Join(root, ".mcp.json"),
	} {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s não deveria existir após falha: %v", path, statErr)
		}
	}
	data, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "custom" {
		t.Fatalf("skill alterada sem --force: %s", data)
	}
}

func TestInstallInvalidSettingsFailsBeforeSkillWrite(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte("{invalido"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewTarget().Install(context.Background(), root, install.Options{Force: true})
	if err == nil {
		t.Fatal("install deveria falhar com JSON inválido")
	}
	if !strings.Contains(err.Error(), settingsPath) || !strings.Contains(err.Error(), "não foi alterado") {
		t.Fatalf("erro sem path/instrução: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".claude", "skills", "aiw-coordinator", "SKILL.md")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("skill não deveria ser criada: %v", statErr)
	}
	data, readErr := os.ReadFile(settingsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "{invalido" {
		t.Fatalf("settings alterado: %s", data)
	}
}

func TestInstallGlobal(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("agents"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("claude"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := mustInstall(t, root, install.Options{Global: true})
	base := filepath.Join(home, ".claude")
	for _, path := range []string{
		filepath.Join(base, "skills", "aiw-coordinator", "SKILL.md"),
		filepath.Join(base, "settings.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("asset global ausente %s: %v", path, err)
		}
	}
	if len(result.Files) != 2 {
		t.Fatalf("Files global = %+v", result.Files)
	}
	if result.Hint != "" {
		t.Fatalf("Hint global = %q", result.Hint)
	}
	if strings.Contains(result.Message, "instruções:") {
		t.Fatalf("modo global não deve detectar AGENTS/CLAUDE: %q", result.Message)
	}
	if _, err := os.Stat(filepath.Join(root, ".mcp.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".mcp.json não deveria ser criado: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".claude não deveria ser criado no root: %v", err)
	}
	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(agents) != "agents" {
		t.Fatalf("AGENTS.md alterado: %s", agents)
	}
}

func TestInstallRespectsCanceledContext(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewTarget().Install(ctx, root, install.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".claude não deveria ser criado: %v", err)
	}
}

func TestInstallIsolation(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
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
		mustInstall(t, root, install.Options{})
		after := snapshotTree(t, filepath.Join(root, ".aiw"))
		if !reflect.DeepEqual(before, after) {
			t.Fatalf(".aiw mudou\nantes: %v\ndepois: %v", before, after)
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
		mustInstall(t, root, install.Options{})
		if _, err := os.Stat(filepath.Join(root, ".aiw")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf(".aiw não deveria ser criado: %v", err)
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s não deveria ser criado: %v", name, err)
			}
		}
	})
}

func TestPackageDoesNotDependOnEngine(t *testing.T) {
	repo := repoRoot(t)
	cmd := exec.Command("go", "list", "-deps", "./internal/claude")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list indisponível: %v", err)
	}
	for _, forbidden := range []string{
		"github.com/donwellus/aiw/internal/config",
		"github.com/donwellus/aiw/internal/engine",
		"github.com/donwellus/aiw/internal/source",
		"github.com/donwellus/aiw/internal/sources",
		"github.com/donwellus/aiw/internal/telemetry",
	} {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.TrimSpace(line) == forbidden {
				t.Fatalf("internal/claude depende de %s", forbidden)
			}
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller falhou")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod não encontrado")
		}
		dir = parent
	}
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
