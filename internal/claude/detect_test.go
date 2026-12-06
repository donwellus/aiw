package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/install"
)

func TestDetectInstructionsFiveScenarios(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	tests := []struct {
		name      string
		agents    *string
		claude    *string
		contains  []string
		wantLines bool
	}{
		{
			name:      "ambos sem import",
			agents:    ptr("agents"),
			claude:    ptr("claude sem import"),
			wantLines: true,
			contains:  []string{"instruções:", "CLAUDE.md", "@AGENTS.md", "adicione"},
		},
		{
			name:      "só AGENTS",
			agents:    ptr("agents"),
			wantLines: true,
			contains:  []string{"instruções:", "AGENTS.md", "2.1.277", "2.1.281", "CLAUDE.md", "@AGENTS.md"},
		},
		{
			name:   "ambos com import",
			agents: ptr("agents"),
			claude: ptr("veja @AGENTS.md para instruções"),
		},
		{
			name:   "só CLAUDE",
			claude: ptr("claude"),
		},
		{
			name: "nenhum",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			before := map[string]*string{
				"AGENTS.md": tt.agents,
				"CLAUDE.md": tt.claude,
			}
			for name, content := range before {
				if content == nil {
					continue
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(*content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			result := mustInstall(t, root, install.Options{})
			hasLine := false
			for _, line := range strings.Split(result.Message, "\n") {
				if strings.HasPrefix(line, "instruções:") {
					hasLine = true
				}
			}
			if hasLine != tt.wantLines {
				t.Fatalf("linha instruções presente = %v, esperado %v: %q", hasLine, tt.wantLines, result.Message)
			}
			for _, fragment := range tt.contains {
				if !strings.Contains(result.Message, fragment) {
					t.Fatalf("Message sem %q: %q", fragment, result.Message)
				}
			}
			for name, content := range before {
				path := filepath.Join(root, name)
				if content == nil {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("%s não deveria ser criado: %v", name, err)
					}
					continue
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != *content {
					t.Fatalf("%s alterado: %s", name, data)
				}
			}
		})
	}
}

func ptr(value string) *string { return &value }
