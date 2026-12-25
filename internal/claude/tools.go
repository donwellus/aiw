package claude

import "strings"

// mcpServerName é o nome do servidor no .mcp.json. O Claude Code qualifica as
// tools como mcp__<servidor>__<tool>.
const mcpServerName = "aiw"

const mcpToolPrefix = "mcp__" + mcpServerName + "__"

// fileReadTools são as ferramentas nativas de leitura de arquivo pré-aprovadas
// para a skill e para permissions.allow.
var fileReadTools = []string{"Read", "Grep", "Glob"}

// readOnlyTools são as tools read-only do catálogo MCP (nomes sem prefixo).
var readOnlyTools = []string{
	"situation",
	"status",
	"report",
	"ci_status",
	"ci_log",
	"runs",
	"run_show",
	"events",
	"daemon_status",
	"update_status",
	"operations",
	"operation_show",
	"questions",
	"diff",
	"clean_preview",
	"refine_preview",
	"review_decision_preview",
	"scope_preview",
	"sources",
	"prepare_issue",
	"config_get",
	"config_preview",
}

// writeTools são as tools de write/flow do catálogo MCP (nomes sem prefixo).
// Nenhuma delas é adicionada a permissions.allow nem a allowed-tools.
var writeTools = []string{
	"pause",
	"unpause",
	"merge",
	"sync_branch",
	"daemon_start",
	"daemon_restart",
	"daemon_stop",
	"resume",
	"approve",
	"release",
	"clean_apply",
	"operation_cancel",
	"cancel",
	"answer",
	"refine",
	"review_decision",
	"scope_apply",
	"create_issue",
	"close_issue",
	"approve_issue",
	"hold",
	"unhold",
	"set_dependencies",
	"ignore_visual_reference",
	"ci_decision",
	"guide",
	"config_apply",
}

// qualifiedTools prefixa os nomes do catálogo MCP com mcp__aiw__.
func qualifiedTools(names []string) []string {
	qualified := make([]string, 0, len(names))
	for _, name := range names {
		qualified = append(qualified, mcpToolPrefix+name)
	}
	return qualified
}

// allowedTools devolve a lista de allowed-tools da skill: as ferramentas de
// leitura de arquivo e as tools read-only do AIW, nesta ordem canônica.
func allowedTools() string {
	names := append([]string{}, fileReadTools...)
	names = append(names, qualifiedTools(readOnlyTools)...)
	return strings.Join(names, ", ")
}

// allowRules devolve os itens canônicos de permissions.allow.
func allowRules() []string {
	rules := append([]string{}, fileReadTools...)
	return append(rules, qualifiedTools(readOnlyTools)...)
}

// askRules devolve os itens canônicos de permissions.ask.
func askRules() []string {
	return qualifiedTools(writeTools)
}
