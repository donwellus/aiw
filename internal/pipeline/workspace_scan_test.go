package pipeline

import (
	"os"
	"strings"
	"testing"
)

// TestNoWorkspaceTestCommandsInPipeline garante que nenhum arquivo de
// internal/pipeline (produção ou teste) lê o campo legado de comandos de teste
// do workspace. Os needles são concatenados para o próprio teste não se
// auto-detectar.
func TestNoWorkspaceTestCommandsInPipeline(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	needles := []string{
		"Workspace." + "TestCommands",
		"workspace." + "test_commands",
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatalf("lendo %s: %v", entry.Name(), err)
		}
		content := string(data)
		for _, needle := range needles {
			if strings.Contains(content, needle) {
				t.Errorf("%s usa o campo legado %q", entry.Name(), needle)
			}
		}
	}
}
