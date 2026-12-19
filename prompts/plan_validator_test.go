package prompts

import (
	"strings"
	"testing"
)

func TestPlanValidatorPromptDocumentsLimitAndSplit(t *testing.T) {
	sel, ok := Embedded().Selected("plan-validator")
	if !ok {
		t.Fatal("prompt plan-validator ausente")
	}
	body := sel.Body
	for _, want := range []string{
		"{{.MaxAddedLines}}",
		"delivery.max_added_lines",
		"linhas adicionadas sem testes",
		"Estime",
		"0 (desativado)",
		"não proponha split por tamanho",
		"DECISION: SPLIT",
		"BLOCKING:",
		"SPLIT:",
		"PART P1:",
		"ESCOPO:",
		"DEPENDS_ON:",
		"DECISION: APPROVED",
		"DECISION: REJECTED",
		"Não altere nenhum arquivo de código.",
		"Não inclua outras linhas DECISION.",
		"Responda em português.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("prompt plan-validator não contém %q:\n%s", want, body)
		}
	}
}
