package prompts

import (
	"strings"
	"testing"
)

func TestEmbeddedScopeContracts(t *testing.T) {
	intake, ok := Embedded().Selected("intake")
	if !ok {
		t.Fatal("intake ausente")
	}
	for _, want := range []string{"SCOPE:", "SCOPE_REASON:", "BOUNDED", "ARCHITECTURAL"} {
		if !strings.Contains(intake.Body, want) {
			t.Fatalf("intake sem %q", want)
		}
	}
	for _, name := range []string{"architect", "plan-validator"} {
		sel, ok := Embedded().Selected(name)
		if !ok {
			t.Fatalf("%s ausente", name)
		}
		for _, want := range []string{".ScopeClass", ".ScopeReason", ".ScopeShortcut", "SCOPE_ESCALATE", "SCOPE_ESCALATE: <motivo>"} {
			if !strings.Contains(sel.Body, want) {
				t.Fatalf("%s sem %q", name, want)
			}
		}
	}
	for _, want := range []string{"SCOPE:", "SCOPE_REASON:", "SCOPE_ESCALATE", "prompts.Data.ScopeClass"} {
		if !strings.Contains(ReadmeMarkdown, want) {
			t.Fatalf("README de prompts sem %q", want)
		}
	}
}
