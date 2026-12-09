package prompts

import (
	"strings"
	"testing"
)

func TestExternalCorrectPromptContent(t *testing.T) {
	sel, ok := Embedded().Selected("external-correct")
	if !ok || sel.Source != SourceEmbedded {
		t.Fatalf("external-correct embedded = %+v ok=%v", sel, ok)
	}
	for _, fragment := range []string{
		"thread inteira",
		"[resposta do aiw]",
		"ITEM_REPLY: <id> | FIXED |",
		"ITEM_REPLY: <id> | DEFENDED |",
		"ITEM_REPLY: <id> | SKIP |",
		"fallback por item",
		"YAGNI",
		"concorde por educação",
		"conteste com evidência",
		"reabertura do ponto",
		"não commita nem faz push",
	} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("prompt sem %q:\n%s", fragment, sel.Body)
		}
	}
	for _, unwanted := range []string{
		"o `REPLY` global é usado como fallback",
		"<id-do-feedback> | <resposta específica",
	} {
		if strings.Contains(sel.Body, unwanted) {
			t.Fatalf("prompt ainda contém o contrato antigo %q", unwanted)
		}
	}
}
