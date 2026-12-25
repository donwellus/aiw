package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type permissionRule struct {
	Action   string `json:"action" yaml:"action"`
	Resource string `json:"resource" yaml:"resource"`
	Effect   string `json:"effect" yaml:"effect"`
}

type agentPermissions struct {
	Permissions []permissionRule `json:"permissions" yaml:"permissions"`
}

type renderedConfig struct {
	Instructions []string                    `json:"instructions"`
	Agents       map[string]agentPermissions `json:"agents"`
}

var planBuildReadOnly = []string{
	"aiw_situation",
	"aiw_runs",
	"aiw_status",
	"aiw_report",
	"aiw_diff",
	"aiw_sources",
	"aiw_questions",
	"aiw_ci_status",
	"aiw_ci_log",
	"aiw_operations",
	"aiw_operation_show",
	"aiw_run_show",
	"aiw_events",
	"aiw_daemon_status",
	"aiw_update_status",
	"aiw_config_get",
}

var aiwWriteFlow = []string{
	"aiw_answer",
	"aiw_approve",
	"aiw_approve_issue",
	"aiw_cancel",
	"aiw_ci_decision",
	"aiw_clean_apply",
	"aiw_clean_preview",
	"aiw_close_issue",
	"aiw_config_apply",
	"aiw_config_preview",
	"aiw_create_issue",
	"aiw_daemon_restart",
	"aiw_guide",
	"aiw_daemon_start",
	"aiw_daemon_stop",
	"aiw_hold",
	"aiw_ignore_visual_reference",
	"aiw_merge",
	"aiw_operation_cancel",
	"aiw_operation_priority",
	"aiw_pause",
	"aiw_prepare_issue",
	"aiw_refine",
	"aiw_refine_preview",
	"aiw_scope_apply",
	"aiw_scope_preview",
	"aiw_release",
	"aiw_review_decision",
	"aiw_review_decision_preview",
	"aiw_resume",
	"aiw_set_dependencies",
	"aiw_sync_branch",
	"aiw_unhold",
	"aiw_unpause",
}

var coordinatorReadOnly = append(append([]string{}, planBuildReadOnly...),
	"aiw_config_preview",
	"aiw_clean_preview",
	"aiw_refine_preview",
	"aiw_review_decision_preview",
	"aiw_scope_preview",
	"aiw_prepare_issue",
)

var coordinatorAllowWrites = []string{
	"aiw_pause",
	"aiw_resume",
	"aiw_cancel",
	"aiw_operation_cancel",
	"aiw_operation_priority",
	"aiw_hold",
	"aiw_unhold",
	"aiw_set_dependencies",
	"aiw_ignore_visual_reference",
}

var coordinatorAsk = []string{
	"aiw_refine",
	"aiw_review_decision",
	"aiw_scope_apply",
	"aiw_unpause",
	"aiw_merge",
	"aiw_daemon_start",
	"aiw_daemon_stop",
	"aiw_daemon_restart",
	"aiw_release",
	"aiw_clean_apply",
	"aiw_config_apply",
	"aiw_sync_branch",
	"aiw_close_issue",
	"aiw_approve_issue",
	"aiw_create_issue",
	"aiw_approve",
	"aiw_answer",
	"aiw_ci_decision",
	"aiw_guide",
}

func matchPattern(pattern, value string) bool {
	if pattern == "*" || pattern == "**" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(value, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == value
}

func effectiveEffect(rules []permissionRule, tool string) string {
	effect := "allow"
	for _, rule := range rules {
		if matchPattern(rule.Action, tool) && matchPattern(rule.Resource, tool) {
			effect = rule.Effect
		}
	}
	return effect
}

func hasRule(rules []permissionRule, action, effect string) bool {
	for _, rule := range rules {
		if rule.Action == action && rule.Effect == effect {
			return true
		}
	}
	return false
}

func renderTestConfig(t *testing.T) renderedConfig {
	t.Helper()
	rendered, err := renderConfig("/usr/bin/aiw", ".opencode/aiw-agents.md")
	if err != nil {
		t.Fatal(err)
	}
	var parsed renderedConfig
	if err := json.Unmarshal([]byte(rendered), &parsed); err != nil {
		t.Fatalf("config não é JSON válido: %v", err)
	}
	return parsed
}

func TestPlanBuildDenyAIWWrites(t *testing.T) {
	parsed := renderTestConfig(t)
	if len(parsed.Instructions) != 1 || parsed.Instructions[0] != ".opencode/aiw-agents.md" {
		t.Fatalf("instructions = %v", parsed.Instructions)
	}
	for _, agent := range []string{"plan", "build"} {
		permissions, ok := parsed.Agents[agent]
		if !ok {
			t.Fatalf("agente %q ausente no config", agent)
		}
		if !hasRule(permissions.Permissions, "aiw_*", "deny") {
			t.Fatalf("%s: deny amplo aiw_* ausente", agent)
		}
		for _, tool := range aiwWriteFlow {
			if effect := effectiveEffect(permissions.Permissions, tool); effect == "allow" {
				t.Fatalf("%s: %s não deveria ser allow (efetivo %q)", agent, tool, effect)
			}
		}
		for _, tool := range planBuildReadOnly {
			if effect := effectiveEffect(permissions.Permissions, tool); effect != "allow" {
				t.Fatalf("%s: %s deveria ser allow (efetivo %q)", agent, tool, effect)
			}
		}
	}
}

func TestPlanBuildKeepGeneralTools(t *testing.T) {
	parsed := renderTestConfig(t)
	for _, agent := range []string{"plan", "build"} {
		permissions, ok := parsed.Agents[agent]
		if !ok {
			t.Fatalf("agente %q ausente no config", agent)
		}
		for _, tool := range []string{"edit", "bash", "webfetch"} {
			if effect := effectiveEffect(permissions.Permissions, tool); effect != "allow" {
				t.Fatalf("%s: %s deveria ser allow (efetivo %q)", agent, tool, effect)
			}
			for _, rule := range permissions.Permissions {
				if rule.Action == tool && rule.Effect == "deny" {
					t.Fatalf("%s: deny inesperado para %s", agent, tool)
				}
			}
		}
	}
}

func coordinatorPermissions(t *testing.T) []permissionRule {
	t.Helper()
	content := string(coordinatorTemplate)
	const delim = "---"
	start := strings.Index(content, delim)
	if start < 0 {
		t.Fatal("frontmatter ausente")
	}
	rest := content[start+len(delim):]
	end := strings.Index(rest, delim)
	if end < 0 {
		t.Fatal("frontmatter não terminado")
	}
	var frontmatter struct {
		Permissions []permissionRule `yaml:"permissions"`
	}
	if err := yaml.Unmarshal([]byte(rest[:end]), &frontmatter); err != nil {
		t.Fatalf("frontmatter inválido: %v", err)
	}
	return frontmatter.Permissions
}

func TestCoordinatorTemplateConfigPermissions(t *testing.T) {
	content := string(coordinatorTemplate)
	if !strings.Contains(content, "<!-- aiw-coordinator: v"+CoordinatorVersion+" -->") {
		t.Fatalf("marcador v%s ausente", CoordinatorVersion)
	}
	if CoordinatorVersion != "19" {
		t.Fatalf("CoordinatorVersion = %q", CoordinatorVersion)
	}
	for _, fragment := range []string{"warnings", "config_warnings", "chave desconhecida"} {
		if !strings.Contains(content, fragment) {
			t.Fatalf("template do coordinator sem %q", fragment)
		}
	}
	permissions := coordinatorPermissions(t)
	for _, tool := range []string{"edit", "bash", "subagent"} {
		if effect := effectiveEffect(permissions, tool); effect != "deny" {
			t.Fatalf("%s deveria ser deny (efetivo %q)", tool, effect)
		}
	}
	for _, tool := range coordinatorReadOnly {
		if effect := effectiveEffect(permissions, tool); effect != "allow" {
			t.Fatalf("%s deveria ser allow (efetivo %q)", tool, effect)
		}
	}
	for _, tool := range coordinatorAllowWrites {
		if effect := effectiveEffect(permissions, tool); effect != "allow" {
			t.Fatalf("%s deveria ser allow (efetivo %q)", tool, effect)
		}
	}
	for _, tool := range coordinatorAsk {
		if effect := effectiveEffect(permissions, tool); effect != "ask" {
			t.Fatalf("%s deveria ser ask (efetivo %q)", tool, effect)
		}
	}
}

func TestCoordinatorTemplateLargeScopeSplit(t *testing.T) {
	content := string(coordinatorTemplate)
	for _, marker := range []string{
		"eixos independentes",
		"8 critérios",
		"escalad",
		"split",
		"#77",
		"#81",
		"#82",
		"#83",
		"#78",
		"depends_on",
		"cancel_run=true",
		"aiw:hold",
		"over-splitting",
		"canceled_state",
		"failed_state: none",
		"tasks.canceled_state",
		"aiw_scope_preview",
		"aiw_scope_apply",
		"Emenda de escopo",
		"confirm=true",
	} {
		if !strings.Contains(content, marker) {
			t.Fatalf("template do coordinator sem marcador de escopo/split: %q", marker)
		}
	}
}

func TestAgentsInstructionsRedirect(t *testing.T) {
	content := string(agentsInstructionsTemplate)
	required := []string{
		"use o AIW-Coordinator",
		"aiw_create_issue",
		"aiw_close_issue",
		"aiw_pause",
		"aiw_resume",
		"aiw_cancel",
		"aiw_approve",
		"aiw_refine",
		"aiw_merge",
		"aiw_daemon_start",
		"aiw_daemon_stop",
		"aiw_daemon_restart",
		"aiw_config_apply",
		"aiw_hold",
		"aiw_unhold",
		"aiw_set_dependencies",
		"aiw_answer",
		"aiw_ci_decision",
		"aiw_sync_branch",
		"aiw_prepare_issue",
		"investigation.md",
		"issue-draft.json",
		"evidence/",
		"attachments",
		"opencode run",
		"--agent",
		"canceled_state",
		"failed_state: none",
		"config_warnings",
		"warnings",
	}
	for _, marker := range required {
		if !strings.Contains(content, marker) {
			t.Fatalf("marcador ausente nas instruções: %q", marker)
		}
	}
}

func TestNoGenericBridgeTool(t *testing.T) {
	for name, content := range map[string]string{
		"config":       configTemplate,
		"coordinator":  string(coordinatorTemplate),
		"instructions": string(agentsInstructionsTemplate),
	} {
		if strings.Contains(content, "aiw_gh") {
			t.Fatalf("%s contém aiw_gh", name)
		}
	}
}

func researchPermissions(t *testing.T) []permissionRule {
	t.Helper()
	content := string(researchAgentTemplate)
	const delim = "---"
	start := strings.Index(content, delim)
	if start < 0 {
		t.Fatal("frontmatter ausente")
	}
	rest := content[start+len(delim):]
	end := strings.Index(rest, delim)
	if end < 0 {
		t.Fatal("frontmatter não terminado")
	}
	var frontmatter struct {
		Permissions []permissionRule `yaml:"permissions"`
	}
	if err := yaml.Unmarshal([]byte(rest[:end]), &frontmatter); err != nil {
		t.Fatalf("frontmatter inválido: %v", err)
	}
	return frontmatter.Permissions
}

func matchPermissionResource(pattern, resource string) bool {
	if pattern == "*" || pattern == "**" {
		return true
	}
	resource = filepath.ToSlash(filepath.Clean(resource))
	if resource == "." || strings.HasPrefix(resource, "../") || resource == ".." {
		return false
	}
	pattern = filepath.ToSlash(filepath.Clean(pattern))
	switch {
	case strings.HasSuffix(pattern, "/**"):
		base := strings.TrimSuffix(pattern, "/**")
		return resource == base || strings.HasPrefix(resource, base+"/")
	case strings.HasSuffix(pattern, "*"):
		return strings.HasPrefix(resource, strings.TrimSuffix(pattern, "*"))
	default:
		return pattern == resource
	}
}

func effectivePermission(rules []permissionRule, action, resource string) string {
	effect := "allow"
	for _, rule := range rules {
		if matchPattern(rule.Action, action) && matchPermissionResource(rule.Resource, resource) {
			effect = rule.Effect
		}
	}
	return effect
}

func TestResearchTemplatePermissions(t *testing.T) {
	rules := researchPermissions(t)
	for _, action := range []string{"read", "glob", "grep", "webfetch", "websearch"} {
		if effect := effectivePermission(rules, action, "."); effect != "allow" {
			t.Fatalf("%s deveria ser allow (efetivo %q)", action, effect)
		}
	}
	for _, path := range []string{".aiw-run/research.md", ".aiw-run/spec.md", ".aiw-run/attachments/img.png"} {
		if effect := effectivePermission(rules, "edit", path); effect != "allow" {
			t.Fatalf("edit %s deveria ser allow (efetivo %q)", path, effect)
		}
	}
	for _, path := range []string{"main.go", "internal/config/config.go", "README.md", ".aiw/config.yaml", ".aiw-run/../main.go", "/tmp/fora/main.go", "../main.go"} {
		if effect := effectivePermission(rules, "edit", path); effect != "deny" {
			t.Fatalf("edit %s deveria ser deny (efetivo %q)", path, effect)
		}
	}
	for _, action := range []string{"subagent", "bash", "shell"} {
		if effect := effectivePermission(rules, action, "."); effect != "deny" {
			t.Fatalf("%s deveria ser deny (efetivo %q)", action, effect)
		}
	}
	// Sem curinga MCP no template: apenas regras explícitas de allow.
	for _, rule := range rules {
		if rule.Effect == "allow" && strings.Contains(rule.Action, "*") {
			t.Fatalf("allow com curinga inesperado: %+v", rule)
		}
	}
	for _, tool := range []string{"aiw_merge", "aiw_create_issue", "aiw_situation", "aiw_config_apply"} {
		if effect := effectivePermission(rules, tool, "."); effect != "deny" {
			t.Fatalf("%s deveria ser deny no agente de pesquisa (efetivo %q)", tool, effect)
		}
	}
}

func TestResearchTemplateVersionAndBoundary(t *testing.T) {
	content := string(researchAgentTemplate)
	if !strings.Contains(content, "<!-- aiw-research: v"+ResearchVersion+" -->") {
		t.Fatalf("marcador v%s ausente", ResearchVersion)
	}
	if ResearchVersion != "1" {
		t.Fatalf("ResearchVersion = %q", ResearchVersion)
	}
	for _, fragment := range []string{"research.md", ".aiw-run/**", "shell", "subagent", "não invente fontes"} {
		if !strings.Contains(content, fragment) {
			t.Fatalf("template de pesquisa sem %q", fragment)
		}
	}
}

func TestRepositoryAssetsMatchTemplates(t *testing.T) {
	rendered, err := renderConfig("aiw", ".opencode/aiw-agents.md")
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join("..", "..", "opencode.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(config, []byte(rendered)) {
		t.Fatal("opencode.jsonc diverge do template renderizado")
	}
	coordinator, err := os.ReadFile(filepath.Join("..", "..", ".opencode", "agents", "aiw-coordinator.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(coordinator, coordinatorTemplate) {
		t.Fatal(".opencode/agents/aiw-coordinator.md diverge do template")
	}
	instructions, err := os.ReadFile(filepath.Join("..", "..", ".opencode", "aiw-agents.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(instructions, agentsInstructionsTemplate) {
		t.Fatal(".opencode/aiw-agents.md diverge do template")
	}
	research, err := os.ReadFile(filepath.Join("..", "..", ".opencode", "agents", "aiw-research.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(research, researchAgentTemplate) {
		t.Fatal(".opencode/agents/aiw-research.md diverge do template")
	}
}
