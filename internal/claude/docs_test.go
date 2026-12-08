package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readDoc(t *testing.T, repo, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, rel))
	if err != nil {
		t.Fatalf("doc ausente %s: %v", rel, err)
	}
	return string(data)
}

func TestDocumentation(t *testing.T) {
	repo := repoRoot(t)
	adr := readDoc(t, repo, "docs/adr/052-instalador-claude.md")
	for _, fragment := range []string{
		"${CLAUDE_PROJECT_DIR:-.}",
		"mcp__aiw__",
		"2.1.277",
		"2.1.281",
		"permissions.ask",
		"AGENTS.md",
		"Explore",
		"Plan",
		"general-purpose",
		"settings.json.bak",
		"não deve ser commitado",
	} {
		if !strings.Contains(adr, fragment) {
			t.Fatalf("ADR sem %q", fragment)
		}
	}

	guide := readDoc(t, repo, "docs/claude.md")
	for _, fragment := range []string{
		"aiw install claude",
		"${CLAUDE_PROJECT_DIR:-.}",
		"permissions.ask",
		"@AGENTS.md",
		"2.1.277",
		"2.1.281",
		"Explore",
		"Plan",
		"general-purpose",
		"settings.json.bak",
		"não deve ser commitado",
		"disable-model-invocation",
	} {
		if !strings.Contains(guide, fragment) {
			t.Fatalf("docs/claude.md sem %q", fragment)
		}
	}

	for _, rel := range []string{"README.md", "docs/coordinator.md"} {
		if !strings.Contains(readDoc(t, repo, rel), "aiw install claude") {
			t.Fatalf("%s sem referência a aiw install claude", rel)
		}
	}

	coordinator := readDoc(t, repo, "docs/coordinator.md")
	for _, fragment := range []string{
		"## Escopo grande e split",
		"#77",
		"#81",
		"#82",
		"#83",
		"#78",
		"depends_on",
		"cancel_run=true",
		"aiw:hold",
		"over-splitting",
		"warnings",
		"config_warnings",
		"chave desconhecida",
	} {
		if !strings.Contains(coordinator, fragment) {
			t.Fatalf("docs/coordinator.md sem %q", fragment)
		}
	}
}
