package pipeline

import (
	"strings"
	"testing"
)

func TestResolveCorrectionOutcomesRefsRangeAndLastWins(t *testing.T) {
	t.Parallel()
	blocking := []string{
		"BLOCKING: a.go:10: falta permissão",
		"BLOCKING: b.go:20: ajustar teste",
	}
	t.Run("referência fora de faixa é descartada", func(t *testing.T) {
		got := resolveCorrectionOutcomes(blocking, "- FIXED [B3]: não existe\n- NEEDS_CLARIFICATION [B0]: zero\n")
		if got != nil {
			t.Fatalf("refs fora de faixa deveriam ser descartadas: %+v", got)
		}
	})
	t.Run("última ocorrência vence", func(t *testing.T) {
		content := strings.Join([]string{
			"- FIXED [B1]: primeiro",
			"  COMANDO: cmd-antigo",
			"- NEEDS_CLARIFICATION [B1]: segundo",
			"  COMANDO SUGERIDO: cmd-final",
		}, "\n")
		got := resolveCorrectionOutcomes(blocking, content)
		if len(got) != len(blocking) || got[0] == nil {
			t.Fatalf("outcomes = %+v", got)
		}
		if got[0].Kind != OutcomeNeedsClarification || got[0].Response != "segundo" || got[0].SuggestedCommand != "cmd-final" {
			t.Fatalf("outcome[0] = %+v", got[0])
		}
		if got[1] != nil {
			t.Fatalf("outcome[1] deveria continuar nil: %+v", got[1])
		}
	})
}

func TestResolveCorrectionOutcomesAmbiguousDiscarded(t *testing.T) {
	t.Parallel()
	t.Run("texto normalizado ambíguo", func(t *testing.T) {
		blocking := []string{
			"BLOCKING: mesmo problema",
			"- mesmo   PROBLEMA",
		}
		got := resolveCorrectionOutcomes(blocking, "FIXED: mesmo problema")
		if got != nil {
			t.Fatalf("associação ambígua por texto deveria ser descartada: %+v", got)
		}
	})
	t.Run("localização ambígua", func(t *testing.T) {
		blocking := []string{
			"BLOCKING: a.go:10: um",
			"BLOCKING: a.go:8-12: dois",
		}
		got := resolveCorrectionOutcomes(blocking, "FIXED: a.go:10 outra descrição")
		if got != nil {
			t.Fatalf("associação ambígua por localização deveria ser descartada: %+v", got)
		}
	})
	t.Run("resposta fora do formato não gera desfecho", func(t *testing.T) {
		for _, content := range []string{
			"corrigi tudo olhando o código",
			"FIXEDLY não é palavra-chave",
			"**FIXEDMENTE** algo",
		} {
			if got := resolveCorrectionOutcomes([]string{"BLOCKING: a.go:1: x"}, content); got != nil {
				t.Fatalf("%q não deveria gerar desfecho: %+v", content, got)
			}
		}
	})
}

func TestMapCorrectionOutcomesPrioritizesNormalizedTextOverLocation(t *testing.T) {
	t.Parallel()
	inputs := []string{"BLOCKING: a.go:10: A"}
	current := []string{
		"BLOCKING: a.go:10: A",
		"BLOCKING: a.go:10: B",
	}
	outcomes := []*CorrectionOutcome{
		{Kind: OutcomeNeedsClarification, Response: "rode o setup", SuggestedCommand: "make setup"},
	}
	mapped := mapCorrectionOutcomes(inputs, outcomes, current)
	if len(mapped) != 2 || mapped[0] == nil || mapped[1] != nil {
		t.Fatalf("match exato de texto deveria vencer a localização compartilhada: %+v", mapped)
	}
	if mapped[0].Kind != OutcomeNeedsClarification || mapped[0].SuggestedCommand != "make setup" {
		t.Fatalf("outcome mapeado = %+v", mapped[0])
	}

	// Sem match de texto, a localização única continua sendo fallback.
	fallback := mapCorrectionOutcomes(
		[]string{"BLOCKING: b.go:20: texto antigo"},
		[]*CorrectionOutcome{{Kind: OutcomeNeedsClarification, Response: "falta dado"}},
		[]string{"BLOCKING: b.go:20: texto novo"},
	)
	if len(fallback) != 1 || fallback[0] == nil || fallback[0].Kind != OutcomeNeedsClarification {
		t.Fatalf("fallback por localização deveria mapear: %+v", fallback)
	}

	// Localização compartilhada sem match de texto é ambígua e descartada.
	ambiguous := mapCorrectionOutcomes(
		[]string{"BLOCKING: c.go:30: texto antigo"},
		[]*CorrectionOutcome{{Kind: OutcomeNeedsClarification, Response: "falta dado"}},
		[]string{"BLOCKING: c.go:30: texto A", "BLOCKING: c.go:30: texto B"},
	)
	if ambiguous != nil {
		t.Fatalf("localização ambígua deveria descartar o desfecho: %+v", ambiguous)
	}
}

func TestResolveCorrectionOutcomesCommandLabelsContinuation(t *testing.T) {
	t.Parallel()
	blocking := []string{"BLOCKING: a.go:10: falta permissão"}
	for _, label := range []string{"COMANDO:", "COMANDO SUGERIDO:", "SUGGESTED_COMMAND:"} {
		t.Run(label, func(t *testing.T) {
			content := "- NEEDS_CLARIFICATION [B1]: rode o setup\n  " + label + " make setup\n"
			got := resolveCorrectionOutcomes(blocking, content)
			if len(got) != 1 || got[0] == nil {
				t.Fatalf("outcomes = %+v", got)
			}
			if got[0].Kind != OutcomeNeedsClarification || got[0].Response != "rode o setup" || got[0].SuggestedCommand != "make setup" {
				t.Fatalf("outcome = %+v", got[0])
			}
		})
	}
	t.Run("caixa mista e ênfase", func(t *testing.T) {
		content := "* **needs_clarification** [B1]: rode\nSUGGESTED_command:  echo ok\nsugerido_comando: ignorado\nCOMANDO:   `make test`   \n"
		got := resolveCorrectionOutcomes(blocking, content)
		if len(got) != 1 || got[0] == nil || got[0].Kind != OutcomeNeedsClarification || got[0].SuggestedCommand != "make test" {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("sem comando fica vazio", func(t *testing.T) {
		got := resolveCorrectionOutcomes(blocking, "DISPUTED [B1]: não se aplica\n")
		if len(got) != 1 || got[0] == nil || got[0].Kind != OutcomeDisputed || got[0].SuggestedCommand != "" {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("associação por texto sem BLOCKING e caixa", func(t *testing.T) {
		got := resolveCorrectionOutcomes(blocking, "- FIXED:   A.GO:10:   FALTA PERMISSÃO\n")
		if len(got) != 1 || got[0] == nil || got[0].Kind != OutcomeFixed || got[0].Response != "A.GO:10:   FALTA PERMISSÃO" {
			t.Fatalf("outcome = %+v", got)
		}
	})
}
