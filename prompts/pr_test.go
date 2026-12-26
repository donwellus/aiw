package prompts

import (
	"bytes"
	"strings"
	"testing"
	"text/template"
)

func TestPromptNamesIncludePR(t *testing.T) {
	names := Embedded().Names()
	if len(names) != 16 {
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
		"{{.SpecPath}}",
		"{{.PlanPath}}",
		"{{.DiffPath}}",
		"{{.TestLogPath}}",
		"{{.ReviewPath}}",
		"{{.ImplementPath}}",
		"{{.PRPath}}",
		"{{.RunID}}",
		"{{.Branch}}",
	} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("prompt pr sem %q", fragment)
		}
	}
	for _, fragment := range []string{"{{.Diff}}", "{{.TestLog}}"} {
		if strings.Contains(sel.Body, fragment) {
			t.Fatalf("prompt pr não deveria conter %q", fragment)
		}
	}
}

func TestPRPromptDoesNotInlineDiffOrTestLog(t *testing.T) {
	sel, ok := Embedded().Selected("pr")
	if !ok {
		t.Fatal("prompt pr ausente")
	}
	for _, fragment := range []string{"{{.Diff}}", "{{.TestLog}}"} {
		if strings.Contains(sel.Body, fragment) {
			t.Fatalf("prompt pr não deveria conter %q", fragment)
		}
	}
	tmpl, err := template.New("pr").Option("missingkey=zero").Parse(sel.Body)
	if err != nil {
		t.Fatalf("parse pr: %v", err)
	}
	data := Data{
		Diff:          "<SENTINELA_DIFF>",
		TestLog:       "<SENTINELA_LOG>",
		DiffPath:      "/work/.aiw-run/diff.patch",
		TestLogPath:   "/work/.aiw-run/test.log",
		ImplementPath: "/work/.aiw-run/implement.md",
		ReviewPath:    "/work/.aiw-run/review.md",
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("render pr: %v", err)
	}
	rendered := buf.String()
	for _, fragment := range []string{"<SENTINELA_DIFF>", "<SENTINELA_LOG>"} {
		if strings.Contains(rendered, fragment) {
			t.Fatalf("prompt pr renderizado não deveria conter %q", fragment)
		}
	}
	for _, fragment := range []string{
		"/work/.aiw-run/diff.patch",
		"/work/.aiw-run/test.log",
		"/work/.aiw-run/implement.md",
		"/work/.aiw-run/review.md",
	} {
		if !strings.Contains(rendered, fragment) {
			t.Fatalf("prompt pr renderizado sem %q", fragment)
		}
	}
}

func TestLoadCustomPRPromptWithLegacyInlineFields(t *testing.T) {
	dir := t.TempDir()
	writePrompt(t, dir, "pr.md", "Legado {{.Diff}} {{.TestLog}} {{.PRPath}}\n")
	set, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings inesperados: %+v", warnings)
	}
	sel, ok := set.Selected("pr")
	if !ok || sel.Source != SourceCustom {
		t.Fatalf("pr custom = %+v ok=%v", sel, ok)
	}
	tmpl, err := template.New("pr").Option("missingkey=zero").Parse(sel.Body)
	if err != nil {
		t.Fatalf("parse pr: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, Data{PRPath: "/work/.aiw-run/pr.md"}); err != nil {
		t.Fatalf("render pr: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, "Legado") || !strings.Contains(got, "/work/.aiw-run/pr.md") {
		t.Fatalf("render legado = %q", got)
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
