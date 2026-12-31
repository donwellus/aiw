package claude

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/install"
	"gopkg.in/yaml.v3"
)

func skillFrontmatter(t *testing.T) (map[string]any, string) {
	t.Helper()
	content := renderSkill()
	if !strings.HasPrefix(content, "---\n") {
		t.Fatal("skill sem frontmatter")
	}
	rest := strings.TrimPrefix(content, "---\n")
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatal("frontmatter sem delimitador final")
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(front), &parsed); err != nil {
		t.Fatalf("frontmatter YAML inválido: %v", err)
	}
	return parsed, body
}

func TestCanonicalToolLists(t *testing.T) {
	if len(fileReadTools) != 3 {
		t.Fatalf("fileReadTools = %d", len(fileReadTools))
	}
	if len(readOnlyTools) != 22 {
		t.Fatalf("readOnlyTools = %d", len(readOnlyTools))
	}
	if len(writeTools) != 27 {
		t.Fatalf("writeTools = %d", len(writeTools))
	}
	seen := map[string]bool{}
	for _, name := range readOnlyTools {
		if seen[name] {
			t.Fatalf("read-only duplicada: %s", name)
		}
		seen[name] = true
	}
	for _, name := range writeTools {
		if seen[name] {
			t.Fatalf("tool em read e write: %s", name)
		}
		seen[name] = true
	}
	if len(allowRules()) != 25 {
		t.Fatalf("allowRules = %d", len(allowRules()))
	}
	if len(askRules()) != 27 {
		t.Fatalf("askRules = %d", len(askRules()))
	}
	for _, rule := range askRules() {
		if !strings.HasPrefix(rule, "mcp__aiw__") {
			t.Fatalf("regra sem prefixo qualificado: %s", rule)
		}
	}
}

func TestSkillFrontmatterAndBody(t *testing.T) {
	front, body := skillFrontmatter(t)
	if front["name"] != "aiw-coordinator" {
		t.Fatalf("name = %v", front["name"])
	}
	description, ok := front["description"].(string)
	if !ok {
		t.Fatalf("description = %T", front["description"])
	}
	if len(description) > 1024 {
		t.Fatalf("description tem %d caracteres (>1024)", len(description))
	}
	lowered := strings.ToLower(description)
	for _, trigger := range []string{
		"criar", "fechar", "issue", "pausar", "retomar", "cancelar", "aprovar",
		"refinar", "intake", "spec", "plan", "merge", "daemon", "config", "hold",
		"depend", "answer", "needs_input", "ci_decision", "guide", "sync_branch",
	} {
		if !strings.Contains(lowered, trigger) {
			t.Fatalf("description sem gatilho %q: %s", trigger, description)
		}
	}

	allowed, ok := front["allowed-tools"].(string)
	if !ok {
		t.Fatalf("allowed-tools = %T", front["allowed-tools"])
	}
	got := strings.Split(allowed, ", ")
	if !reflect.DeepEqual(got, allowRules()) {
		t.Fatalf("allowed-tools divergente\n got: %v\nwant: %v", got, allowRules())
	}
	for _, write := range writeTools {
		if containsString(got, "mcp__aiw__"+write) {
			t.Fatalf("write %s pré-aprovada em allowed-tools", write)
		}
	}
	if _, ok := front["disable-model-invocation"]; ok {
		t.Fatal("disable-model-invocation deve ser omitido (default false)")
	}

	rendered := renderSkill()
	if strings.Contains(rendered, "{{") {
		t.Fatal("placeholder não renderizado")
	}
	if !strings.Contains(rendered, "<!-- aiw-coordinator: v10 -->") {
		t.Fatal("marcador v10 ausente")
	}

	for _, required := range []string{
		"aiw-coordinator",
		"mcp__aiw__situation",
		"mcp__aiw__report",
		"mcp__aiw__runs",
		"mcp__aiw__run_show",
		"mcp__aiw__events",
		"mcp__aiw__ci_status",
		"mcp__aiw__ci_log",
		"mcp__aiw__ci_decision",
		"mcp__aiw__guide",
		"mcp__aiw__questions",
		"mcp__aiw__answer",
		"mcp__aiw__refine_preview",
		"mcp__aiw__refine",
		"mcp__aiw__scope_preview",
		"mcp__aiw__scope_apply",
		"mcp__aiw__sources",
		"mcp__aiw__prepare_issue",
		"mcp__aiw__create_issue",
		"mcp__aiw__close_issue",
		"mcp__aiw__set_dependencies",
		"mcp__aiw__hold",
		"mcp__aiw__unhold",
		"mcp__aiw__config_get",
		"mcp__aiw__config_preview",
		"mcp__aiw__config_apply",
		"mcp__aiw__daemon_start",
		"mcp__aiw__daemon_restart",
		"mcp__aiw__daemon_stop",
		"mcp__aiw__sync_branch",
		"mcp__aiw__merge",
		"allowed-tools",
		"permissions.ask",
		"needs_input",
		"waiting_ci",
		"remediating",
		"resolving_conflict",
		"Explore",
		"Plan",
		"general-purpose",
		".claude/agents",
		"Nunca edite arquivos",
		"confirma",
		"eixos independentes",
		"8 critérios",
		"escalad",
		"split",
		"#77",
		"#81",
		"#82",
		"#83",
		"cancel_run=true",
		"canceled_state",
		"failed_state: none",
		"tasks.canceled_state",
		"warnings",
		"config_warnings",
		"chave desconhecida",
		"Emenda de escopo no review",
		"scope_apply",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("corpo da skill sem %q", required)
		}
	}
}

func TestInstallNeverPreApprovesWrites(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"permissions":{"allow":["mcp__aiw__create_issue"],"ask":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, root, install.Options{})

	settings := readSettings(t, settingsPath)
	permissions := permissionsOf(t, settings)
	allowRaw := permissions["allow"].([]any)
	if allowRaw[0] != "mcp__aiw__create_issue" {
		t.Fatalf("regra preexistente de write não foi preservada: %v", allowRaw)
	}
	allow := stringEntries(t, permissions["allow"])
	ask := stringEntries(t, permissions["ask"])
	if countString(ask, "mcp__aiw__create_issue") != 1 {
		t.Fatalf("write preexistente também deve estar em ask: %v", ask)
	}
	if len(ask) != len(writeTools) {
		t.Fatalf("ask = %d itens, esperado %d", len(ask), len(writeTools))
	}
	for _, write := range askRules() {
		if !containsString(ask, write) {
			t.Fatalf("ask sem %s", write)
		}
	}

	delta := append([]string{}, allow...)
	delta = removeString(delta, "mcp__aiw__create_issue")
	if !reflect.DeepEqual(delta, allowRules()) {
		t.Fatalf("delta de allow divergente\n got: %v\nwant: %v", delta, allowRules())
	}
	for _, write := range askRules() {
		if containsString(delta, write) {
			t.Fatalf("instalador adicionou write %s a allow", write)
		}
	}

	front, _ := skillFrontmatter(t)
	allowed := front["allowed-tools"].(string)
	allowedEntries := strings.Split(allowed, ", ")
	for _, write := range writeTools {
		if containsString(allowedEntries, "mcp__aiw__"+write) {
			t.Fatalf("allowed-tools contém write %s", write)
		}
	}
}

func TestInstallDoesNotCreateCustomAgents(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	mustInstall(t, root, install.Options{})
	if _, err := os.Stat(filepath.Join(root, ".claude", "agents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".claude/agents não deveria existir: %v", err)
	}
	if found := findFileNames(t, root, "aiw-plan", "aiw-build"); len(found) > 0 {
		t.Fatalf("agentes customizados criados: %v", found)
	}
}

func removeString(items []string, unwanted string) []string {
	result := make([]string, 0, len(items))
	removed := false
	for _, item := range items {
		if !removed && item == unwanted {
			removed = true
			continue
		}
		result = append(result, item)
	}
	return result
}
