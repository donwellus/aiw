package pipeline

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReviewPendingLegacyJSONAndNormalization(t *testing.T) {
	t.Parallel()
	legacy := &RunState{ID: "run-legacy-pending", Status: "paused"}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "review_pending") {
		t.Fatalf("run sem pendência não deveria serializar review_pending: %s", data)
	}
	if normalizedReviewPending(legacy) != nil || hasReviewPendingBlockers(legacy) || hasRecordedEvidence(legacy) {
		t.Fatal("run legado sem review_pending deveria normalizar para nil/false")
	}

	var loaded RunState
	raw := `{"id":"run-legacy-pending","status":"paused","review_pending":{"blockers":[{"id":"b1","text":"BLOCKING: a.go:1: x"},{"id":"b2","text":"BLOCKING: b.go:2: y","status":""}]}}`
	if err := json.Unmarshal([]byte(raw), &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending == nil || len(loaded.ReviewPending.Blockers) != 2 {
		t.Fatalf("review_pending carregado = %+v", loaded.ReviewPending)
	}
	normalized := normalizedReviewPending(&loaded)
	if normalized == nil {
		t.Fatal("normalizedReviewPending devolveu nil")
	}
	for _, blocker := range normalized.Blockers {
		if blocker.Status != ReviewBlockerStatusPending {
			t.Fatalf("status vazio deveria normalizar para pending: %+v", blocker)
		}
	}
	// Cópia defensiva não muta o estado original.
	normalized.Blockers[0].Status = ReviewBlockerStatusEvidenceRecorded
	normalized.Blockers[0].Parts = append(normalized.Blockers[0].Parts, 9)
	if loaded.ReviewPending.Blockers[0].Status != "" || len(loaded.ReviewPending.Blockers[0].Parts) != 0 {
		t.Fatalf("normalização mutou o estado original: %+v", loaded.ReviewPending.Blockers[0])
	}
	if hasReviewPendingBlockers(&loaded) != true || hasRecordedEvidence(&loaded) {
		t.Fatalf("classificação base incorreta: blockers=%v evidence=%v", hasReviewPendingBlockers(&loaded), hasRecordedEvidence(&loaded))
	}
}

func TestUpdateReviewPendingClassificationAndMixedGroups(t *testing.T) {
	t.Parallel()
	run := &RunState{ID: "run-mixed"}
	blocking := []string{
		"BLOCKING: a.go:10: falta permissão",
		"BLOCKING: b.go:20: ajustar teste",
		"BLOCKING: c.go:30: sem desfecho",
	}
	partsByBlocker := map[string][]int{
		blocking[0]: {2, 1, 2},
		blocking[1]: {3},
	}
	outcomes := []*CorrectionOutcome{
		{Kind: OutcomeNeedsClarification, Response: "rode o setup", SuggestedCommand: "make setup"},
		{Kind: OutcomeFixed, Response: "ajustei"},
		nil,
	}
	next, human, fixable, changed := updateReviewPending(run, nil, blocking, partsByBlocker, outcomes, 2, nil)
	if !changed || next == nil || len(human) != 1 || len(fixable) != 2 {
		t.Fatalf("classificação inesperada: next=%+v human=%+v fixable=%+v changed=%v", next, human, fixable, changed)
	}
	if human[0].Index != 0 || fixable[0].Index != 1 || fixable[1].Index != 2 {
		t.Fatalf("grupos inesperados: human=%+v fixable=%+v", human, fixable)
	}
	blocker := next.Blockers[0]
	if blocker.ID != "b1" || blocker.Status != ReviewBlockerStatusPending ||
		blocker.Missing != "rode o setup" || blocker.SuggestedCommand != "make setup" ||
		!slices.Equal(blocker.Parts, []int{1, 2}) || blocker.FromRound != 2 || blocker.Text != blocking[0] {
		t.Fatalf("bloqueio humano = %+v", blocker)
	}

	// Segunda rodada: bloqueio já persistido continua humano mesmo sem novo
	// NEEDS_CLARIFICATION; novo NC ganha ID estável b2; FIXED/DISPUTED/ausência
	// permanecem corrigíveis; classes misturadas preservam os dois grupos.
	blocking2 := []string{
		blocking[0],
		"BLOCKING: b.go:20: ajustar teste",
		"BLOCKING: d.go:40: outra dependência",
		"BLOCKING: e.go:50: sem nova resposta",
	}
	outcomes2 := []*CorrectionOutcome{
		{Kind: OutcomeFixed, Response: "sem NC"},
		{Kind: OutcomeDisputed, Response: "discordo"},
		{Kind: OutcomeNeedsClarification, Response: "falta token", SuggestedCommand: "export TOKEN=..."},
		nil,
	}
	next2, human2, fixable2, changed2 := updateReviewPending(run, next, blocking2, partsByBlocker, outcomes2, 3, nil)
	if !changed2 || next2 == nil || len(human2) != 2 || len(fixable2) != 2 {
		t.Fatalf("segunda rodada inesperada: next=%+v human=%+v fixable=%+v changed=%v", next2, human2, fixable2, changed2)
	}
	if next2.Blockers[0].ID != "b1" || next2.Blockers[0].Missing != "rode o setup" ||
		next2.Blockers[0].SuggestedCommand != "make setup" || next2.Blockers[0].FromRound != 2 {
		t.Fatalf("bloqueio persistido não preservou campos/ID: %+v", next2.Blockers[0])
	}
	if next2.Blockers[1].ID != "b2" || next2.Blockers[1].Text != blocking2[2] ||
		next2.Blockers[1].Missing != "falta token" || next2.Blockers[1].SuggestedCommand != "export TOKEN=..." ||
		next2.Blockers[1].FromRound != 3 {
		t.Fatalf("novo bloqueio humano = %+v", next2.Blockers[1])
	}
	if fixable2[0].Index != 1 || fixable2[1].Index != 3 {
		t.Fatalf("fixáveis segunda rodada = %+v", fixable2)
	}

	// Novo NC atualiza Missing/SuggestedCommand do mesmo ID; novo NC sem comando
	// limpa o comando sugerido.
	outcomes3 := []*CorrectionOutcome{
		{Kind: OutcomeNeedsClarification, Response: "rode de novo", SuggestedCommand: "make again"},
		nil,
		{Kind: OutcomeNeedsClarification, Response: "agora falta outro dado"},
		nil,
	}
	next3, _, _, changed3 := updateReviewPending(run, next2, blocking2[:3], partsByBlocker, outcomes3, 4, nil)
	if !changed3 || next3 == nil || len(next3.Blockers) != 2 {
		t.Fatalf("terceira rodada inesperada: next=%+v changed=%v", next3, changed3)
	}
	if next3.Blockers[0].ID != "b1" || next3.Blockers[0].Missing != "rode de novo" ||
		next3.Blockers[0].SuggestedCommand != "make again" || next3.Blockers[0].FromRound != 2 {
		t.Fatalf("b1 atualizado = %+v", next3.Blockers[0])
	}
	if next3.Blockers[1].ID != "b2" || next3.Blockers[1].Missing != "agora falta outro dado" ||
		next3.Blockers[1].SuggestedCommand != "" || next3.Blockers[1].FromRound != 3 {
		t.Fatalf("b2 atualizado = %+v", next3.Blockers[1])
	}

	// Sem mudanças materiais changed=false; o bloqueio que a revisão deixou de
	// reportar sai da lista (a revisão é a fonte de verdade).
	noChange, _, _, changed4 := updateReviewPending(run, next3, blocking2[:3], partsByBlocker, outcomes3, 4, nil)
	if changed4 || noChange == nil || len(noChange.Blockers) != 2 {
		t.Fatalf("repetição idêntica deveria ser stable: changed=%v next=%+v", changed4, noChange)
	}
	removed, humanRemoved, fixableRemoved, changed5 := updateReviewPending(run, next3, []string{blocking2[2]}, nil, nil, 5, nil)
	if !changed5 || removed == nil || len(removed.Blockers) != 1 || removed.Blockers[0].ID != "b2" {
		t.Fatalf("remoção de bloqueio inesperada: removed=%+v changed=%v", removed, changed5)
	}
	if len(humanRemoved) != 1 || humanRemoved[0].Index != 0 || len(fixableRemoved) != 0 {
		t.Fatalf("classificação após remoção: human=%+v fixable=%+v", humanRemoved, fixableRemoved)
	}

	// Revisão sem nenhum bloqueio e sem evidências limpa ReviewPending.
	if cleared, _, _, _ := updateReviewPending(run, next3, nil, nil, nil, 5, nil); cleared != nil {
		t.Fatalf("revisão sem bloqueios deveria limpar pendência: %+v", cleared)
	}
}

func TestUpdateReviewPendingMatchingByLocationAndAmbiguity(t *testing.T) {
	t.Parallel()
	run := &RunState{ID: "run-loc"}
	prev := &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{
			{ID: "b1", Text: "BLOCKING: a.go:10: falta permissão", Status: ReviewBlockerStatusPending, FromRound: 1, Missing: "rode"},
			{ID: "b2", Text: "BLOCKING: b.go:20: outro", Status: ReviewBlockerStatusPending, FromRound: 1},
			{ID: "b3", Text: "BLOCKING: c.go:30: duplicado", Status: ReviewBlockerStatusPending, FromRound: 1},
			{ID: "b4", Text: "BLOCKING: c.go:30: duplicado", Status: ReviewBlockerStatusPending, FromRound: 1},
		},
	}
	// Texto mudou levemente, mas localização única a.go:10 casa com b1.
	next, human, fixable, changed := updateReviewPending(run, prev, []string{"BLOCKING: a.go:10: redação mudou"}, nil, nil, 2, nil)
	if !changed || next == nil || len(human) != 1 || len(fixable) != 0 {
		t.Fatalf("associação por localização falhou: next=%+v human=%+v fixable=%+v", next, human, fixable)
	}
	if next.Blockers[0].ID != "b1" || next.Blockers[0].Missing != "rode" || next.Blockers[0].FromRound != 1 {
		t.Fatalf("b1 por localização = %+v", next.Blockers[0])
	}

	// Texto com localização que casa dois bloqueios persistidos é ambíguo e
	// deve ficar corrigível (não inventar pendência).
	next2, human2, fixable2, _ := updateReviewPending(run, prev, []string{"BLOCKING: c.go:30: outra redação"}, nil, nil, 2, nil)
	if len(human2) != 0 || len(fixable2) != 1 || next2 != nil {
		t.Fatalf("localização ambígua não deveria criar pendência: next=%+v human=%+v fixable=%+v", next2, human2, fixable2)
	}
	// Texto normalizado ambíguo entre dois bloqueios persistidos também não casa.
	if matched := findPersistedBlocker(prev, "- C.GO:30:   DUPLICADO"); matched != nil {
		t.Fatalf("texto ambíguo não deveria casar: %+v", matched)
	}
	if matched := findPersistedBlocker(prev, "BLOCKING: z.go:99: inexistente"); matched != nil {
		t.Fatalf("texto inexistente não deveria casar: %+v", matched)
	}
}

func TestUpdateReviewPendingEvidenceAppliedAndInsufficient(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	prev := &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{
			{ID: "b1", Text: "BLOCKING: a.go:10: falta permissão", Status: ReviewBlockerStatusEvidenceRecorded, Missing: "rode", SuggestedCommand: "make setup", Parts: []int{1}, FromRound: 1},
			{ID: "b2", Text: "BLOCKING: b.go:20: outro", Status: ReviewBlockerStatusPending, FromRound: 1},
		},
		Evidence: []ReviewEvidenceRecord{
			{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now, DiffHash: "diff-a", Content: "dado", Bytes: 4},
		},
	}
	run := &RunState{ID: "run-ev"}
	next, human, fixable, changed := updateReviewPending(run, prev, []string{"BLOCKING: a.go:10: falta permissão"}, nil, nil, 2, []string{"ev-1"})
	if !changed || next == nil || len(human) != 1 || len(fixable) != 0 {
		t.Fatalf("resultado inesperado: next=%+v human=%+v fixable=%+v changed=%v", next, human, fixable, changed)
	}
	if len(next.Blockers) != 1 || next.Blockers[0].ID != "b1" || next.Blockers[0].Status != ReviewBlockerStatusEvidenceInsufficient {
		t.Fatalf("bloqueio deveria virar evidence_insufficient: %+v", next.Blockers)
	}
	if len(next.Evidence) != 1 || !next.Evidence[0].Applied || next.Evidence[0].Content != "dado" {
		t.Fatalf("evidência deveria permanecer e ficar Applied=true: %+v", next.Evidence)
	}
	if !hasRecordedEvidence(&RunState{ReviewPending: &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Status: ReviewBlockerStatusEvidenceRecorded}},
	}}) {
		t.Fatal("bloqueio evidence_recorded deveria contar como evidência gravada")
	}
	if hasRecordedEvidence(&RunState{}) {
		t.Fatal("run sem pendência não deveria contar como evidência gravada")
	}
	if hasRecordedEvidence(&RunState{ReviewPending: next}) {
		t.Fatal("bloqueio evidence_insufficient não deveria contar como evidência gravada")
	}

	// Sem bloqueios reportados, a evidência é preservada para auditoria e
	// marcada aplicada.
	cleared, _, _, changed := updateReviewPending(run, next, nil, nil, nil, 2, []string{"ev-1"})
	if !changed || cleared == nil || len(cleared.Blockers) != 0 || len(cleared.Evidence) != 1 || !cleared.Evidence[0].Applied {
		t.Fatalf("limpeza com evidência inesperada: cleared=%+v changed=%v", cleared, changed)
	}
	if hasReviewPendingBlockers(&RunState{ReviewPending: cleared}) {
		t.Fatal("pendência sem blockers não deveria contar como bloqueios ativos")
	}

	// Bloqueio que casa com pendência persistida é humano mesmo sem NC.
	blocking := []string{"BLOCKING: b.go:20: outro"}
	next, human, fixable, changed = updateReviewPending(run, prev, blocking, nil, nil, 2, nil)
	if !changed || next == nil || len(human) != 1 || len(fixable) != 0 || next.Blockers[0].ID != "b2" {
		t.Fatalf("match com pendência persistida falhou: next=%+v human=%+v fixable=%+v", next, human, fixable)
	}
}

func TestNormalizeBlockerTextAndLocationAmbiguity(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"  -  BLOCKING:  A.go:10   Falta   X  ": "a.go:10 falta x",
		"* Blocking: B.go:20":                   "b.go:20",
		"Sem prefixo   com  espaços":            "sem prefixo com espaços",
	}
	for input, want := range cases {
		if got := normalizeBlockerText(input); got != want {
			t.Fatalf("normalizeBlockerText(%q) = %q; esperado %q", input, got, want)
		}
	}
	if loc, ok := blockerLocationOf("BLOCKING: a.go:10-12: x"); !ok || loc.Path != "a.go" || loc.Start != 10 || loc.End != 12 {
		t.Fatalf("location = %+v ok=%v", loc, ok)
	}
	if _, ok := blockerLocationOf("BLOCKING: a.go:0: x"); ok {
		t.Fatal("faixa inválida não deveria ter localização")
	}
	a := reviewBlockerLocation{Path: "a.go", Start: 10, End: 12}
	b := reviewBlockerLocation{Path: "a.go", Start: 12, End: 15}
	c := reviewBlockerLocation{Path: "a.go", Start: 13, End: 14}
	if !locationsOverlap(a, b) || locationsOverlap(a, c) {
		t.Fatalf("overlap inesperado: a=%+v b=%+v c=%+v", a, b, c)
	}
	prev := &ReviewPendingState{Blockers: []ReviewPendingBlocker{
		{ID: "b1", Text: "BLOCKING: a.go:10: x"},
		{ID: "b2", Text: "BLOCKING: a.go:8-12: y"},
	}}
	if matched := findPersistedBlocker(prev, "BLOCKING: a.go:10: outra coisa"); matched != nil {
		t.Fatalf("localização sobreposta ambígua deveria retornar nil: %+v", matched)
	}
}

func TestReviewPendingSummaryAndHelpers(t *testing.T) {
	t.Parallel()
	if got := ReviewPendingSummary(nil); got != "" {
		t.Fatalf("summary nil = %q", got)
	}
	recordedAt := time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC)
	run := &RunState{
		ID: "run-summary",
		ReviewPending: &ReviewPendingState{
			Blockers: []ReviewPendingBlocker{
				{ID: "b1", Text: "BLOCKING: a.go:10: falta permissão", Missing: "rode o setup", SuggestedCommand: "make setup", Parts: []int{2, 1}, Status: ReviewBlockerStatusPending},
				{ID: "b2", Text: "BLOCKING: b.go:20: ainda bloqueado", Status: ReviewBlockerStatusEvidenceInsufficient},
				{ID: "b3", Text: "BLOCKING: c.go:30: aguardando revisão", Status: ReviewBlockerStatusEvidenceRecorded},
			},
			Evidence: []ReviewEvidenceRecord{
				{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: recordedAt, DiffHash: "diff-a", Bytes: 5},
				{ID: "ev-2", BlockerIDs: []string{"b2"}, Author: "bia", RecordedAt: recordedAt, DiffHash: "diff-b", Bytes: 7, Applied: true},
			},
		},
	}
	summary := ReviewPendingSummary(run)
	for _, want := range []string{
		"pendência humana na revisão da run run-summary",
		"b1 [pendente] BLOCKING: a.go:10: falta permissão",
		"falta: rode o setup",
		"comando sugerido: make setup",
		"partes: 1, 2",
		`aiw evidence run-summary --blocker b1`,
		"b2 [evidência insuficiente] BLOCKING: b.go:20: ainda bloqueado",
		"b3 [evidência registrada]",
		"ev-1 [não aplicada] autor=ana",
		"registrada_em=2026-01-02T03:04:05.000000123Z",
		"bytes=5 diff_hash=diff-a",
		"ev-2 [aplicada] autor=bia",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary sem %q:\n%s", want, summary)
		}
	}
	if again := ReviewPendingSummary(run); again != summary {
		t.Fatalf("summary não determinístico:\n%s\n---\n%s", summary, again)
	}
	needed := evidenceNeededBlockers(run.ReviewPending)
	if len(needed) != 2 || needed[0].ID != "b1" || needed[1].ID != "b2" {
		t.Fatalf("evidenceNeededBlockers = %+v", needed)
	}
	texts := pendingBlockerTexts(run)
	if !slices.Equal(texts, []string{"BLOCKING: a.go:10: falta permissão", "BLOCKING: b.go:20: ainda bloqueado", "BLOCKING: c.go:30: aguardando revisão"}) {
		t.Fatalf("pendingBlockerTexts = %+v", texts)
	}
}
