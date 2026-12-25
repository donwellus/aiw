package prompts

import (
	"bytes"
	"strings"
	"testing"
	"text/template"
)

func TestPromptNamesIncludePR(t *testing.T) {
	names := Embedded().Names()
	if len(names) != 14 {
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
	selSync, ok := Embedded().Selected("external-sync")
	if !ok || selSync.Source != SourceEmbedded {
		t.Fatalf("external-sync embedded = %+v ok=%v", selSync, ok)
	}
	for _, fragment := range []string{"DECISION: ABSORB|CONFLICT", "DADOS_NAO_CONFIAVEIS", "{{.SpecPath}}", "{{.PlanPath}}", "{{.ExternalCommits}}", "{{.ExternalDiff}}"} {
		if !strings.Contains(selSync.Body, fragment) {
			t.Fatalf("prompt external-sync sem %q", fragment)
		}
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

func TestPromptsPreserveExternalCommitsSection(t *testing.T) {
	summary := "Commits externos absorvidos (1):\n- abcdef123456 Fulano <fulano@example.com> (@fulano): ajuste externo\nResumo: compatível\nArtefato: .aiw-run/external-sync.md\n"
	names := []string{"implement", "correct", "ci-correct", "conflict-correct", "external-correct", "review"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			sel, ok := Embedded().Selected(name)
			if !ok {
				t.Fatalf("prompt %s ausente", name)
			}
			tmpl, err := template.New(name).Option("missingkey=zero").Parse(sel.Body)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			render := func(data Data) string {
				t.Helper()
				var buf bytes.Buffer
				if err := tmpl.Execute(&buf, data); err != nil {
					t.Fatalf("render %s: %v", name, err)
				}
				return buf.String()
			}
			withSummary := render(Data{ExternalCommitsSummary: summary})
			for _, fragment := range []string{"Commits externos absorvidos por outro ator", "abcdef123456", "@fulano", "ajuste externo", "compatível"} {
				if !strings.Contains(withSummary, fragment) {
					t.Fatalf("prompt %s sem %q:\n%s", name, fragment, withSummary)
				}
			}
			withoutSummary := render(Data{})
			if strings.Contains(withoutSummary, "Commits externos absorvidos por outro ator") {
				t.Fatalf("prompt %s não deveria renderizar seção sem resumo (CONFLICT/run legada):\n%s", name, withoutSummary)
			}
		})
	}
}
