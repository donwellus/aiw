package pipeline

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseValidatorDecisionSplit(t *testing.T) {
	t.Parallel()
	text := `DECISION: SPLIT
ESTIMATE: 1800
BLOCKING: estimativa de 1800 linhas excede o limite de 1000
BLOCKING: dividir em duas entregas
SPLIT:
PART P1: Base do recurso
  ESCOPO: Implementar a base do recurso
PART P2: Integração
  ESCOPO: Integrar a base ao fluxo
  DEPENDS_ON: P1
`
	decision := parseValidatorDecision(text)
	if decision.Kind != validatorSplit {
		t.Fatalf("Kind = %v, esperado split", decision.Kind)
	}
	if decision.Estimate != 1800 {
		t.Fatalf("Estimate = %d", decision.Estimate)
	}
	if len(decision.Blockers) != 2 {
		t.Fatalf("Blockers = %+v", decision.Blockers)
	}
	want := []validatorPart{
		{ID: "P1", Title: "Base do recurso", Scope: "Implementar a base do recurso"},
		{ID: "P2", Title: "Integração", Scope: "Integrar a base ao fluxo", DependsOn: []string{"P1"}},
	}
	if !reflect.DeepEqual(decision.Parts, want) {
		t.Fatalf("Parts = %+v, esperado %+v", decision.Parts, want)
	}
}

func TestParseValidatorDecisionSplitToleranceAndDependencies(t *testing.T) {
	t.Parallel()
	text := `- decision: split
- estimate: 900
* blocking: estimativa acima do limite
split :
- part p1: Primeira
  - escopo: Escopo da primeira
* part p3: Terceira
  * depends_on: p1, P2 p1 p3 inexistente
  * escopo: Escopo da terceira
part p2: Segunda
  escopo: Escopo da segunda
  depends_on: P3
`
	decision := parseValidatorDecision(text)
	if decision.Kind != validatorSplit {
		t.Fatalf("Kind = %v", decision.Kind)
	}
	if decision.Estimate != 900 {
		t.Fatalf("Estimate = %d", decision.Estimate)
	}
	if len(decision.Parts) != 3 {
		t.Fatalf("Parts = %+v", decision.Parts)
	}
	if decision.Parts[0].ID != "p1" || decision.Parts[0].Scope != "Escopo da primeira" {
		t.Fatalf("parte 1 = %+v", decision.Parts[0])
	}
	if !reflect.DeepEqual(decision.Parts[1].DependsOn, []string{"p1", "p2"}) {
		t.Fatalf("dependências da parte 3 = %+v", decision.Parts[1].DependsOn)
	}
	if !reflect.DeepEqual(decision.Parts[2].DependsOn, []string{"p3"}) {
		t.Fatalf("dependências da parte 2 = %+v", decision.Parts[2].DependsOn)
	}
}

func TestParseValidatorDecisionSplitInvalidProposal(t *testing.T) {
	t.Parallel()
	t.Run("sem seção split", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: SPLIT\nBLOCKING: grande demais\n")
		if decision.Kind != validatorSplit {
			t.Fatalf("Kind = %v", decision.Kind)
		}
		if len(decision.Parts) != 0 {
			t.Fatalf("Parts = %+v", decision.Parts)
		}
		if len(decision.Blockers) != 2 || !strings.Contains(decision.Blockers[0], "grande demais") {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
		if !strings.Contains(decision.Blockers[1], "SPLIT inválida") {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
	t.Run("uma parte sem blocking", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: SPLIT\nSPLIT:\nPART P1: Única\n  ESCOPO: tudo\n")
		if decision.Kind != validatorSplit {
			t.Fatalf("Kind = %v", decision.Kind)
		}
		if len(decision.Parts) != 1 {
			t.Fatalf("Parts = %+v", decision.Parts)
		}
		if len(decision.Blockers) != 2 {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
		if !strings.Contains(decision.Blockers[1], "sem BLOCKING detalhado") {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
}

func TestParseValidatorDecisionRegression(t *testing.T) {
	t.Parallel()
	t.Run("approved", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: APPROVED\n")
		if decision.Kind != validatorApproved || len(decision.Blockers) != 0 {
			t.Fatalf("decisão = %+v", decision)
		}
	})
	t.Run("approved com blocking", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: APPROVED\nBLOCKING: pendência\n")
		if decision.Kind == validatorApproved {
			t.Fatalf("decisão = %+v", decision)
		}
		if len(decision.Blockers) != 1 || !strings.Contains(decision.Blockers[0], "pendência") {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: REJECTED\nBLOCKING: falta passo\n")
		if decision.Kind != validatorRejected {
			t.Fatalf("decisão = %+v", decision)
		}
		if len(decision.Blockers) != 1 || !strings.Contains(decision.Blockers[0], "falta passo") {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
	t.Run("ausência de decision", func(t *testing.T) {
		decision := parseValidatorDecision("texto qualquer\n")
		if decision.Kind == validatorApproved {
			t.Fatalf("decisão = %+v", decision)
		}
		if len(decision.Blockers) != 1 || decision.Blockers[0] != "validador não retornou DECISION" {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
	t.Run("rejected sem blocking", func(t *testing.T) {
		decision := parseValidatorDecision("DECISION: REJECTED\n")
		if decision.Kind != validatorRejected {
			t.Fatalf("decisão = %+v", decision)
		}
		if len(decision.Blockers) != 1 || decision.Blockers[0] != "validador rejeitou sem BLOCKING detalhado" {
			t.Fatalf("Blockers = %+v", decision.Blockers)
		}
	})
	t.Run("prefixos", func(t *testing.T) {
		decision := parseValidatorDecision("- DECISION: APPROVED\n")
		if decision.Kind != validatorApproved {
			t.Fatalf("decisão = %+v", decision)
		}
		decision = parseValidatorDecision("* DECISION: REJECTED\n* BLOCKING: problema\n")
		if decision.Kind != validatorRejected || len(decision.Blockers) != 1 {
			t.Fatalf("decisão = %+v", decision)
		}
	})
}
