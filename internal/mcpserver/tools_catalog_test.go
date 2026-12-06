package mcpserver

import "testing"

func TestToolCatalogHasNoGenericBridge(t *testing.T) {
	for _, allowWrite := range []bool{false, true} {
		tools := toolDefinitions(allowWrite)
		if allowWrite && len(tools) != 44 {
			t.Fatalf("allowWrite=%v: catálogo com %d tools, esperado 44", allowWrite, len(tools))
		}
		if len(tools) == 0 {
			t.Fatalf("allowWrite=%v: catálogo vazio", allowWrite)
		}
		for _, tool := range tools {
			name, _ := tool["name"].(string)
			if name == "gh" || name == "aiw_gh" {
				t.Fatalf("allowWrite=%v: tool-ponte genérica exposta: %s", allowWrite, name)
			}
		}
	}
}
