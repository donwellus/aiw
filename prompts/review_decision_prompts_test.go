package prompts

import (
	"strings"
	"testing"
)

func TestReviewDecisionPrompts(t *testing.T) {
	sel, ok := Embedded().Selected("review-decision-preview")
	if !ok {
		t.Fatal("prompt review-decision-preview ausente")
	}
	for _, fragment := range []string{"JSON estrito", "scope", "SCOPE_CHANGE", "{{.HumanDecisions}}", "{{.ReviewDecisionFeedback}}", "{{.ReviewDecisionSpec}}", "{{.ReviewDecisionPlan}}"} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("review-decision-preview sem %q", fragment)
		}
	}
	sel, ok = Embedded().Selected("proportional-review")
	if !ok {
		t.Fatal("prompt proportional-review ausente")
	}
	for _, fragment := range []string{"DECISION: APPROVED", "BLOCKED", "BLOCKING:", "{{.ProportionalDiff}}", "{{.ReviewDecisionSpec}}", "{{.HumanDecisions}}"} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("proportional-review sem %q", fragment)
		}
	}
	sel, ok = Embedded().Selected("external-correct")
	if !ok {
		t.Fatal("prompt external-correct ausente")
	}
	for _, fragment := range []string{"{{.HumanDecisions}}", "não pode mudar requisitos, spec ou plano", "emenda", "REJECT", "DEFER"} {
		if !strings.Contains(sel.Body, fragment) {
			t.Fatalf("external-correct sem %q", fragment)
		}
	}
}
