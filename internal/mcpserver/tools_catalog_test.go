package mcpserver

import "testing"

func TestToolCatalogHasNoGenericBridge(t *testing.T) {
	for _, allowWrite := range []bool{false, true} {
		tools := toolDefinitions(allowWrite)
		if allowWrite && len(tools) != 46 {
			t.Fatalf("allowWrite=%v: catálogo com %d tools, esperado 46", allowWrite, len(tools))
		}
		if len(tools) == 0 {
			t.Fatalf("allowWrite=%v: catálogo vazio", allowWrite)
		}
		hasEvidence := false
		for _, tool := range tools {
			name, _ := tool["name"].(string)
			if name == "gh" || name == "aiw_gh" {
				t.Fatalf("allowWrite=%v: tool-ponte genérica exposta: %s", allowWrite, name)
			}
			if name == "evidence" {
				hasEvidence = true
			}
		}
		if !allowWrite && hasEvidence {
			t.Fatal("tool evidence (escrita/confirmação) não pode aparecer no catálogo com allowWrite=false")
		}
		if allowWrite && !hasEvidence {
			t.Fatal("tool evidence deveria aparecer no catálogo com allowWrite=true")
		}
	}
	if !writeTool("evidence") {
		t.Fatal("writeTool(\"evidence\") deveria ser true")
	}
}
