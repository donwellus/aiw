package prompts

import (
	"strings"
	"testing"
)

func TestPromptNamesIncludePR(t *testing.T) {
	names := Embedded().Names()
	if len(names) != 13 {
		t.Fatalf("nomes = %v", names)
	}
	found := false
	for _, name := range names {
		if name == "pr" {
			found = true
		}
	}
	if !found {
		t.Fatalf("pr ausente em %v", names)
	}
	sel, ok := Embedded().Selected("pr")
	if !ok || sel.Source != SourceEmbedded {
		t.Fatalf("pr embedded = %+v ok=%v", sel, ok)
	}
}

func TestPRPromptContent(t *testing.T) {
	sel, _ := Embedded().Selected("pr")
	for _, fragment := range []string{
		"AGENTS.md",
		"CLAUDE.md",
		"CONTRIBUTING.md",
		"pull_request_template",
		"PULL_REQUEST_TEMPLATE",
		"title:",
		"256",
		"aiw:",
		"ID da run",
		"{{.PRPath}}",
		"{{.RunID}}",
		"{{.Branch}}",
	} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("prompt pr sem %q", fragment)
		}
	}
}

func TestCorrectPromptsCommitProtocol(t *testing.T) {
	for _, name := range []string{"external-correct", "ci-correct"} {
		sel, ok := Embedded().Selected(name)
		if !ok {
			t.Fatalf("prompt %s ausente", name)
		}
		for _, fragment := range []string{
			"AGENTS.md",
			"CLAUDE.md",
			"CONTRIBUTING.md",
			"COMMIT:",
			"72",
			"aiw:",
		} {
			if !strings.Contains(sel.Body, fragment) {
				t.Fatalf("prompt %s sem %q", name, fragment)
			}
		}
	}
}
