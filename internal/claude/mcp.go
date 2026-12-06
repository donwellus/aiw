package claude

import "fmt"

// managedMCPServer é a entrada integralmente gerenciada em mcpServers.aiw.
// ${CLAUDE_PROJECT_DIR:-.} cai para o diretório corrente quando a variável não
// está definida; a forma sem default poderia passar o token literal ao servidor.
func managedMCPServer() map[string]any {
	return map[string]any{
		"command": "aiw",
		"args":    []any{"--root", "${CLAUDE_PROJECT_DIR:-.}", "mcp", "--allow-write"},
	}
}

// mergeMCP preserva chaves de topo e servidores de terceiros e substitui a
// entrada gerenciada mcpServers.aiw por inteiro.
func mergeMCP(existing map[string]any) (map[string]any, error) {
	merged, err := deepCopyObject(existing)
	if err != nil {
		return nil, err
	}
	servers := map[string]any{}
	if raw, ok := merged["mcpServers"]; ok {
		typed, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("mcpServers deve ser um objeto JSON")
		}
		servers = typed
	}
	servers[mcpServerName] = managedMCPServer()
	merged["mcpServers"] = servers
	return merged, nil
}
