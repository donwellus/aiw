package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/prompts"
)

func TestResolveCorrectionOutcomesFormatsAndAssociation(t *testing.T) {
	t.Parallel()
	blocking := []string{
		"BLOCKING: a.go:10: falta permissão",
		"BLOCKING: b.go:20: ajustar teste",
	}
	content := strings.Join([]string{
		"- `FIXED` [B2]: ajustei o teste",
		"* **NEEDS_CLARIFICATION** [B1]: rode o setup",
		"  COMANDO: make setup",
		"SUGGESTED_COMMAND: echo ok",
	}, "\n")
	outcomes := resolveCorrectionOutcomes(blocking, content)
	if len(outcomes) != 2 || outcomes[0] == nil || outcomes[1] == nil {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	if outcomes[0].Kind != OutcomeNeedsClarification || outcomes[0].Response != "rode o setup" ||
		outcomes[0].SuggestedCommand != "echo ok" {
		t.Fatalf("outcome[0] = %+v", outcomes[0])
	}
	if outcomes[1].Kind != OutcomeFixed || outcomes[1].Response != "ajustei o teste" {
		t.Fatalf("outcome[1] = %+v", outcomes[1])
	}

	textFallback := "FIXED: a.go:10: falta permissão"
	out := resolveCorrectionOutcomes(blocking, textFallback)
	if len(out) != 2 || out[0] == nil || out[0].Kind != OutcomeFixed || out[1] != nil {
		t.Fatalf("fallback por texto = %+v", out)
	}
	locFallback := "NEEDS_CLARIFICATION: b.go:20 falta contexto\nCOMANDO SUGERIDO: touch x"
	out = resolveCorrectionOutcomes(blocking, locFallback)
	if len(out) != 2 || out[1] == nil || out[1].Kind != OutcomeNeedsClarification || out[1].SuggestedCommand != "touch x" {
		t.Fatalf("fallback por localização = %+v", out)
	}
	if got := resolveCorrectionOutcomes(blocking, "FIXEDLY isto não é desfecho"); got != nil {
		t.Fatalf("prosa não deveria gerar desfecho: %+v", got)
	}
}

func TestReviewEvidenceDigestAndCheckpoint(t *testing.T) {
	t.Parallel()
	recordedAt, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05Z")
	if err != nil {
		t.Fatal(err)
	}
	rec := ReviewEvidenceRecord{
		ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", Content: "dado",
		DiffHash: "diff-a", RecordedAt: recordedAt,
	}
	if reviewEvidenceDigest(nil, "diff-a") != "" {
		t.Fatal("digest sem evidência deveria ser vazio")
	}
	d1 := reviewEvidenceDigest([]ReviewEvidenceRecord{rec}, "diff-a")
	if d1 == "" {
		t.Fatal("digest vazio")
	}
	if stale := reviewEvidenceDigest([]ReviewEvidenceRecord{rec}, "diff-b"); stale == d1 {
		t.Fatal("digest deveria mudar quando diff atual difere (stale)")
	}
	changed := rec
	changed.Content = "outro dado"
	if reviewEvidenceDigest([]ReviewEvidenceRecord{changed}, "diff-a") == d1 {
		t.Fatal("digest deveria mudar com conteúdo diferente")
	}

	store := reviewCheckpointStore{}
	putReviewCheckpoint(&store, 1, []string{"a.go"}, "hash", "", "sem evidência")
	if content, ok := findReviewCheckpoint(store, 1, []string{"a.go"}, "hash", ""); !ok || content != "sem evidência" {
		t.Fatalf("cache hit legado falhou: ok=%v content=%q", ok, content)
	}
	if _, ok := findReviewCheckpoint(store, 1, []string{"a.go"}, "hash", d1); ok {
		t.Fatal("evidência nova não deveria casar com checkpoint sem evidência")
	}
	putReviewCheckpoint(&store, 1, []string{"a.go"}, "hash", d1, "com evidência")
	if content, ok := findReviewCheckpoint(store, 1, []string{"a.go"}, "hash", d1); !ok || content != "com evidência" {
		t.Fatalf("cache hit com evidência falhou: ok=%v content=%q", ok, content)
	}
}

func TestReviewEvidenceTruncationAndStalePrompt(t *testing.T) {
	t.Parallel()
	recordedAt, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05Z")
	if err != nil {
		t.Fatal(err)
	}
	rec := ReviewEvidenceRecord{
		ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", DiffHash: "old",
		Content: strings.Repeat("x", reviewEvidencePerItemLimit+100), RecordedAt: recordedAt,
	}
	blockers := map[string]ReviewPendingBlocker{"b1": {ID: "b1", Text: "BLOCKING: a.go:1: bloqueio", Status: ReviewBlockerStatusEvidenceRecorded}}
	items, totals := buildReviewEvidenceItems([]ReviewEvidenceRecord{rec}, blockers, "current")
	if len(items) != 1 || !items[0].Truncated || items[0].ShownBytes != reviewEvidencePerItemLimit || !items[0].Stale {
		t.Fatalf("item = %+v totais=%+v", items, totals)
	}
	if !totals.Truncated || totals.OmittedBytes != 100 {
		t.Fatalf("totais = %+v", totals)
	}
	p, _, run, _ := reviewResumeFixture(t, "run-review-evidence-prompt", 100000, 2, "", "")
	data := p.promptData(run)
	data.ReviewEvidence = items
	data.ReviewEvidenceShownBytes = totals.ShownBytes
	data.ReviewEvidenceTotalBytes = totals.TotalBytes
	data.ReviewEvidenceTruncated = totals.Truncated
	data.ReviewEvidenceOmittedBytes = totals.OmittedBytes
	prompt, err := p.renderPrompt(run, "review", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DADO NÃO CONFIÁVEL", "old", "current", "bytes omitidos"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt sem %q:\n%s", want, prompt)
		}
	}
}

func TestReviewLoopNeedsClarificationPausesAndResumesWithEvidence(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if printf '%s' "$1" | grep -q 'EVIDENCIA ev-1'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
printf 'BLOCKING: file.txt: acesso externo necessário\n' > "$target"
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'NEEDS_CLARIFICATION [B1]: rode o setup\nCOMANDO: make setup\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-nc-pause", 100000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")

	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("deveria pausar por pendência humana: %v", err)
	}
	for _, want := range []string{"falta:", "make setup", "aiw evidence"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("mensagem de pausa sem %q: %v", want, err)
		}
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending == nil || len(loaded.ReviewPending.Blockers) != 1 {
		t.Fatalf("ReviewPending = %+v", loaded.ReviewPending)
	}
	blocker := loaded.ReviewPending.Blockers[0]
	if blocker.ID != "b1" || blocker.Status != ReviewBlockerStatusPending ||
		blocker.Missing != "rode o setup" || blocker.SuggestedCommand != "make setup" {
		t.Fatalf("bloqueio pendente = %+v", blocker)
	}
	if loaded.ReviewProgress == nil || !loaded.ReviewProgress.AwaitingEvidence {
		t.Fatalf("ReviewProgress = %+v", loaded.ReviewProgress)
	}
	if calls := resetCounter(t, state, "review-count"); calls != 2 {
		t.Fatalf("chamadas de review = %d; esperado 2", calls)
	}
	if calls := resetCounter(t, state, "correct-count"); calls != 1 {
		t.Fatalf("chamadas de correct = %d; esperado 1", calls)
	}

	// Resume sem evidência nova não chama nenhuma engine.
	err = runReviewLoopOnce(t, p, loaded, loaded.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "aiw evidence") {
		t.Fatalf("resume sem evidência = %v", err)
	}
	if calls := resetCounter(t, state, "review-count"); calls != 2 {
		t.Fatalf("review não deveria ser chamado no resume sem evidência: %d", calls)
	}

	// Registra evidência diretamente no estado e recarrega (simula restart).
	diff, err := p.snapshotDiff(loaded)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	loaded.ReviewPending.Blockers[0].Status = ReviewBlockerStatusEvidenceRecorded
	loaded.ReviewPending.Evidence = append(loaded.ReviewPending.Evidence, ReviewEvidenceRecord{
		ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana",
		RecordedAt: now, DiffHash: ReviewDiffHash(diff),
		Content: "evidência humana de teste", Bytes: len("evidência humana de teste"),
	})
	loaded.ReviewPending.UpdatedAt = now
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, reloaded, reloaded.stage("review")); err != nil {
		t.Fatalf("review pós-evidência aprovando: %v", err)
	}
	if calls := resetCounter(t, state, "review-count"); calls != 3 {
		t.Fatalf("chamadas de review após evidência = %d; esperado 3", calls)
	}
	prompt, err := os.ReadFile(filepath.Join(state, "review-prompt-3.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "EVIDENCIA ev-1") || !strings.Contains(string(prompt), "evidência humana de teste") {
		t.Fatalf("prompt de revisão sem evidência:\n%s", prompt)
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Blockers) != 0 || len(after.ReviewPending.Evidence) != 1 || !after.ReviewPending.Evidence[0].Applied {
		t.Fatalf("estado final = %+v", after.ReviewPending)
	}
	events := reviewEventsNamed(t, cfg, run.ID, "review.evidence.resumed")
	if len(events) != 1 {
		t.Fatalf("review.evidence.resumed = %d: %+v", len(events), events)
	}
	pendingEvents := reviewEventsNamed(t, cfg, run.ID, "review.pending_human")
	if len(pendingEvents) == 0 {
		t.Fatal("review.pending_human ausente")
	}
}

func TestReviewEvidenceTotalCapKeepsMetadataMarker(t *testing.T) {
	t.Parallel()
	recordedAt, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05Z")
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("x", reviewEvidencePerItemLimit+4096)
	var records []ReviewEvidenceRecord
	for i := 1; i <= 3; i++ {
		records = append(records, ReviewEvidenceRecord{
			ID:         fmt.Sprintf("ev-%d", i),
			BlockerIDs: []string{"b1"},
			Author:     "ana",
			RecordedAt: recordedAt.Add(time.Duration(i) * time.Second),
			DiffHash:   "old",
			Content:    content,
			Bytes:      len(content),
		})
	}
	blockers := map[string]ReviewPendingBlocker{
		"b1": {ID: "b1", Text: "BLOCKING: a.go:1: bloqueio", Status: ReviewBlockerStatusEvidenceRecorded},
	}
	items, totals := buildReviewEvidenceItems(records, blockers, "current")
	if len(items) != 3 {
		t.Fatalf("itens = %d; esperado 3 (inclusive os sem bytes disponíveis)", len(items))
	}
	if items[0].ShownBytes != reviewEvidencePerItemLimit || items[1].ShownBytes != reviewEvidenceTotalLimit-reviewEvidencePerItemLimit {
		t.Fatalf("bytes exibidos inesperados: %+v", items)
	}
	if items[2].ShownBytes != 0 || items[2].Content != "" || !items[2].Truncated ||
		items[2].TotalBytes != len(content) || items[2].OmittedBytes != len(content) ||
		items[2].EvidenceID != "ev-3" || items[2].Author != "ana" || !items[2].Stale {
		t.Fatalf("item omitido deveria manter metadados/marcador: %+v", items[2])
	}
	if !totals.Truncated || totals.ShownBytes != reviewEvidenceTotalLimit ||
		totals.TotalBytes != 3*len(content) || totals.OmittedBytes != 3*len(content)-reviewEvidenceTotalLimit {
		t.Fatalf("totais = %+v", totals)
	}

	p, _, run, _ := reviewResumeFixture(t, "run-evidence-total-cap", 100000, 2, "", "")
	data := p.promptData(run)
	data.ReviewEvidence = items
	data.ReviewEvidenceShownBytes = totals.ShownBytes
	data.ReviewEvidenceTotalBytes = totals.TotalBytes
	data.ReviewEvidenceTruncated = totals.Truncated
	data.ReviewEvidenceOmittedBytes = totals.OmittedBytes
	prompt, err := p.renderPrompt(run, "review", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"DADO NÃO CONFIÁVEL",
		"Evidência ev-3",
		"AVISO: evidência registrada para outra versão do código",
		"Bloco de evidências truncado:",
		fmt.Sprintf("%d de %d bytes exibidos", reviewEvidenceTotalLimit, 3*len(content)),
		fmt.Sprintf("%d bytes omitidos no total", 3*len(content)-reviewEvidenceTotalLimit),
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt sem %q:\n%s", want, prompt)
		}
	}
	ids := applyReviewEvidenceToData(&prompts.Data{}, records, blockers, "current")
	if len(ids) != 3 || ids[0] != "ev-1" || ids[1] != "ev-2" || ids[2] != "ev-3" {
		t.Fatalf("applyReviewEvidenceToData ids = %v", ids)
	}
}

func TestReviewLoopMixedFixableAndPendingHuman(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
if printf '%s' "$1" | grep -q 'correction-round-2.md'; then
  printf 'BLOCKING: file.txt: acesso externo necessário\n' > "$target"
else
  printf 'BLOCKING: file.txt: ajustar teste\nBLOCKING: file.txt: acesso externo necessário\n' > "$target"
fi
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
if printf '%s' "$1" | grep -q 'correction-round-1.md'; then
  printf '%s\n' '- FIXED [B1]: ajustei o teste' '- NEEDS_CLARIFICATION [B2]: rode o setup' '  COMANDO: make setup' > "$target"
else
  printf -- '- FIXED [B1]: ajustado\n' > "$target"
fi
printf 'fix\n' >> file.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-mixed-evidence-flow", 10000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	probe := probeCalls(p)
	var blockersDuringMixed string
	probe.during("stage.correction#2", func() {
		data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md"))
		if err == nil {
			blockersDuringMixed = string(data)
		}
	})

	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("fluxo misto deveria pausar na pendência final: %v", err)
	}
	for _, want := range []string{"acesso externo necessário", "falta: rode o setup", "make setup", "aiw evidence"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("mensagem final sem %q: %v", want, err)
		}
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("correções = %d; esperado 2 (rodada mista + final)", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 3 {
		t.Fatalf("revisões = %d; esperado 3", got)
	}
	correctPrompt1 := readReviewStateFile(t, state, "correct-prompt-1.txt")
	if !strings.Contains(correctPrompt1, "ajustar teste") || !strings.Contains(correctPrompt1, "acesso externo necessário") {
		t.Fatalf("correção 1 deveria receber os dois bloqueios:\n%s", correctPrompt1)
	}
	correctPrompt2 := readReviewStateFile(t, state, "correct-prompt-2.txt")
	if !strings.Contains(correctPrompt2, "ajustar teste") || strings.Contains(correctPrompt2, "acesso externo necessário") {
		t.Fatalf("correção 2 deveria receber apenas o corrigível:\n%s", correctPrompt2)
	}
	for _, want := range []string{"## Pendências humanas", "acesso externo necessário", "ajustar teste", "make setup", "aiw evidence"} {
		if !strings.Contains(blockersDuringMixed, want) {
			t.Fatalf("review-blockers.md durante fluxo misto sem %q:\n%s", want, blockersDuringMixed)
		}
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending == nil || len(loaded.ReviewPending.Blockers) != 1 {
		t.Fatalf("ReviewPending final = %+v", loaded.ReviewPending)
	}
	blocker := loaded.ReviewPending.Blockers[0]
	if blocker.ID != "b1" || blocker.Text != "BLOCKING: file.txt: acesso externo necessário" ||
		blocker.Missing != "rode o setup" || blocker.SuggestedCommand != "make setup" ||
		blocker.Status != ReviewBlockerStatusPending {
		t.Fatalf("bloqueio humano final = %+v", blocker)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 2 || loaded.ReviewProgress.Step != ReviewStepReview ||
		!loaded.ReviewProgress.AwaitingEvidence {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func setupPartPendingFixture(t *testing.T, runID string) (*Pipeline, *config.Config, *RunState, string) {
	t.Helper()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s' "$1" | grep -q 'EVIDENCIA ev-1'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
if [ "$part" = "review-part-1.md" ]; then
  printf 'BLOCKING: a/one.txt: acesso externo necessário\n' > "$target"
else
  printf 'APROVADO\n' > "$target"
fi
`
	p, cfg, run, state := reviewResumeFixture(t, runID, 260, 2, reviewTail, "")
	writeThreePartWorktreeFiles(t, run)
	writeReviewWorkFile(t, run, "correction-round-1.md", "- NEEDS_CLARIFICATION [B1]: rode o setup\n  COMANDO: make setup\n")
	run.Status = "paused"
	run.ReviewProgress = &ReviewProgressState{
		Round:            1,
		Step:             ReviewStepReview,
		CorrectionInputs: []string{"BLOCKING: a/one.txt: acesso externo necessário"},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); !errors.Is(err, ErrPaused) {
		t.Fatalf("pausa por pendência esperada, err = %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending == nil || len(loaded.ReviewPending.Blockers) != 1 || loaded.ReviewPending.Blockers[0].ID != "b1" {
		t.Fatalf("pendência inicial = %+v", loaded.ReviewPending)
	}
	return p, cfg, loaded, state
}

func recordEvidenceOnPending(t *testing.T, p *Pipeline, run *RunState, content string) string {
	t.Helper()
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.ReviewPending.Blockers[0].Status = ReviewBlockerStatusEvidenceRecorded
	run.ReviewPending.Evidence = append(run.ReviewPending.Evidence, ReviewEvidenceRecord{
		ID: "ev-1", BlockerIDs: []string{run.ReviewPending.Blockers[0].ID}, Author: "ana",
		RecordedAt: now, DiffHash: ReviewDiffHash(diff), Content: content, Bytes: len(content),
	})
	run.ReviewPending.UpdatedAt = now
	return ReviewDiffHash(diff)
}

func TestReviewLoopEvidenceByPartsSurgicalResume(t *testing.T) {
	t.Parallel()
	p, cfg, loaded, state := setupPartPendingFixture(t, "run-evidence-surgical")
	if loaded.ReviewPending.Blockers[0].Parts == nil || len(loaded.ReviewPending.Blockers[0].Parts) != 1 || loaded.ReviewPending.Blockers[0].Parts[0] != 1 {
		t.Fatalf("Parts do bloqueio = %v; esperado [1]", loaded.ReviewPending.Blockers[0].Parts)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || !loaded.ReviewProgress.AwaitingEvidence {
		t.Fatalf("progresso antes da evidência = %+v", loaded.ReviewProgress)
	}
	recordEvidenceOnPending(t, p, loaded, "dado humano de teste")
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadRun(cfg, loaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforePart1 := callCount(t, state, "review-part-1.md")
	beforePart2 := callCount(t, state, "review-part-2.md")
	beforePart3 := callCount(t, state, "review-part-3.md")
	if beforePart1 != 1 || beforePart2 != 1 || beforePart3 != 1 {
		t.Fatalf("chamadas antes da retomada: p1=%d p2=%d p3=%d", beforePart1, beforePart2, beforePart3)
	}

	if err := runReviewLoopOnce(t, p, reloaded, reloaded.stage("review")); err != nil {
		t.Fatalf("retomada cirúrgica: %v", err)
	}
	if got := callCount(t, state, "review-part-1.md"); got != beforePart1+1 {
		t.Fatalf("parte 1 chamadas = %d; esperado %d", got, beforePart1+1)
	}
	if got := callCount(t, state, "review-part-2.md"); got != beforePart2 {
		t.Fatalf("parte 2 não deveria chamar engine: %d", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != beforePart3 {
		t.Fatalf("parte 3 não deveria chamar engine: %d", got)
	}
	reused := reviewEventsNamed(t, cfg, reloaded.ID, "review.part.reused")
	if len(reused) != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2: %+v", len(reused), reused)
	}
	seenParts := map[float64]bool{}
	for _, event := range reused {
		seenParts[event["part"].(float64)] = true
	}
	if !seenParts[2] || !seenParts[3] || seenParts[1] {
		t.Fatalf("partes reutilizadas inesperadas: %+v", reused)
	}
	resumed := reviewEventsNamed(t, cfg, reloaded.ID, "review.evidence.resumed")
	if len(resumed) != 1 {
		t.Fatalf("review.evidence.resumed = %d; esperado 1", len(resumed))
	}
	if evIDs, _ := resumed[0]["evidence_ids"].([]any); len(evIDs) != 1 || evIDs[0] != "ev-1" {
		t.Fatalf("review.evidence.resumed evidence_ids = %v", resumed[0]["evidence_ids"])
	}
	if blockerIDs, _ := resumed[0]["blocker_ids"].([]any); len(blockerIDs) != 1 || blockerIDs[0] != "b1" {
		t.Fatalf("review.evidence.resumed blocker_ids = %v", resumed[0]["blocker_ids"])
	}
	if parts, _ := resumed[0]["parts"].([]any); len(parts) != 1 || parts[0] != float64(1) {
		t.Fatalf("review.evidence.resumed parts = %v", resumed[0]["parts"])
	}
	lastReview := resetCounter(t, state, "review-count")
	if lastReview != 4 {
		t.Fatalf("review-count após retomada = %d; esperado 4 (3 iniciais + parte 1)", lastReview)
	}
	prompt := readReviewStateFile(t, state, fmt.Sprintf("review-prompt-%d.txt", lastReview))
	for _, want := range []string{"Evidência ev-1", "dado humano de teste", "EVIDENCIA ev-1", "DADO NÃO CONFIÁVEL"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt da parte 1 sem %q:\n%s", want, prompt)
		}
	}
	after, err := LoadRun(cfg, reloaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Blockers) != 0 ||
		len(after.ReviewPending.Evidence) != 1 || !after.ReviewPending.Evidence[0].Applied {
		t.Fatalf("estado final = %+v", after.ReviewPending)
	}
	if after.ReviewProgress == nil || after.ReviewProgress.Round != 1 || after.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso final = %+v", after.ReviewProgress)
	}
}

func TestReviewLoopPostEvidenceResumePreservesDifferenceModeAndPartition(t *testing.T) {
	t.Parallel()
	const limit = 260
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s' "$1" | grep -q 'EVIDENCIA ev-1'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
if [ "$part" = "review-part-1.md" ]; then
  printf 'BLOCKING: a/one.txt:1: acesso externo necessário\n' > "$target"
else
  printf 'APROVADO\n' > "$target"
fi
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
printf -- '- NEEDS_CLARIFICATION [B1]: rode o setup\n  COMANDO: make setup\n' > "$target"
printf '%s\n' '` + strings.Repeat("n", 200) + `' > a/one.txt
printf '%s\n' '` + strings.Repeat("m", 200) + `' > b/two.txt
printf '%s\n' '` + strings.Repeat("p", 200) + `' > c/three.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-evidence-diff-parts", limit, 2, reviewTail, correctTail)
	writeThreePartWorktreeFiles(t, run)
	// Arquivo extra que não muda na correção: a partição do diff completo
	// (rodada 0, 4 partes) difere da partição da diferença (rodada 1, 3 partes).
	writeTestFile(t, filepath.Join(run.Worktree, "d", "four.txt"), strings.Repeat("q", 200)+"\n")

	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("pendência humana na rodada de diferença deveria pausar: %v", err)
	}
	modeEvents := reviewModeEventsForRound(t, cfg, run.ID, 1)
	if len(modeEvents) == 0 || modeEvents[len(modeEvents)-1]["mode"] != ReviewModeDifference {
		t.Fatalf("rodada 1 deveria rodar em modo diferença: %+v", modeEvents)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending == nil || len(loaded.ReviewPending.Blockers) != 1 {
		t.Fatalf("pendência inicial = %+v", loaded.ReviewPending)
	}
	blocker := loaded.ReviewPending.Blockers[0]
	if blocker.ID != "b1" || !slices.Equal(blocker.Parts, []int{1}) {
		t.Fatalf("bloqueio pendente = %+v; esperado b1 na parte 1", blocker)
	}
	for _, target := range []string{"review-part-1.md", "review-part-2.md", "review-part-3.md"} {
		if got := callCount(t, state, target); got != 2 {
			t.Fatalf("chamadas %s antes da evidência = %d; esperado 2 (rodada 0 + diferença)", target, got)
		}
	}
	if got := callCount(t, state, "review-part-4.md"); got != 1 {
		t.Fatalf("parte 4 (fora da diferença) chamadas = %d; esperado 1 (só rodada 0)", got)
	}

	recordEvidenceOnPending(t, p, loaded, "dado humano para diferença")
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforePart1 := callCount(t, state, "review-part-1.md")
	beforePart2 := callCount(t, state, "review-part-2.md")
	beforePart3 := callCount(t, state, "review-part-3.md")
	beforePart4 := callCount(t, state, "review-part-4.md")
	if err := runReviewLoopOnce(t, p, reloaded, reloaded.stage("review")); err != nil {
		t.Fatalf("retomada pós-evidência: %v", err)
	}
	if got := callCount(t, state, "review-part-1.md"); got != beforePart1+1 {
		t.Fatalf("parte 1 chamadas = %d; esperado %d", got, beforePart1+1)
	}
	if got := callCount(t, state, "review-part-2.md"); got != beforePart2 {
		t.Fatalf("parte 2 não deveria chamar engine na retomada: %d", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != beforePart3 {
		t.Fatalf("parte 3 não deveria chamar engine na retomada: %d", got)
	}
	if got := callCount(t, state, "review-part-4.md"); got != beforePart4 {
		t.Fatalf("parte 4 não deveria chamar engine na retomada: %d", got)
	}
	reused := reviewEventsNamed(t, cfg, reloaded.ID, "review.part.reused")
	if len(reused) != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2 (partes 2 e 3): %+v", len(reused), reused)
	}
	seenParts := map[float64]bool{}
	for _, event := range reused {
		seenParts[event["part"].(float64)] = true
	}
	if !seenParts[2] || !seenParts[3] || seenParts[1] {
		t.Fatalf("partes reutilizadas inesperadas: %+v", reused)
	}
	if resumed := reviewEventsNamed(t, cfg, reloaded.ID, "review.evidence.resumed"); len(resumed) != 1 {
		t.Fatalf("review.evidence.resumed = %d; esperado 1: %+v", len(resumed), resumed)
	}
	lastReview := resetCounter(t, state, "review-count")
	if lastReview != 8 {
		t.Fatalf("review-count após retomada = %d; esperado 8 (4 rodada 0 + 3 diferença + 1 parte 1)", lastReview)
	}
	prompt := readReviewStateFile(t, state, fmt.Sprintf("review-prompt-%d.txt", lastReview))
	for _, want := range []string{"Evidência ev-1", "dado humano para diferença", "EVIDENCIA ev-1", "DADO NÃO CONFIÁVEL"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt da parte 1 sem %q:\n%s", want, prompt)
		}
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Blockers) != 0 ||
		len(after.ReviewPending.Evidence) != 1 || !after.ReviewPending.Evidence[0].Applied {
		t.Fatalf("estado final = %+v", after.ReviewPending)
	}
	if after.ReviewProgress == nil || after.ReviewProgress.Round != 1 || after.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso final = %+v", after.ReviewProgress)
	}
}

func TestReviewLoopEvidenceInsufficientPausesAndNewEvidenceReapproves(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if printf '%s' "$1" | grep -q 'EVIDENCIA ev-2'; then
  printf 'APROVADO\n' > "$target"
else
  printf 'BLOCKING: file.txt: acesso externo necessário\n' > "$target"
fi
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'NEEDS_CLARIFICATION [B1]: rode o setup\nCOMANDO: make setup\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-evidence-insufficient", 10000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); !errors.Is(err, ErrPaused) {
		t.Fatalf("primeira pausa esperada: %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	recordEvidenceOnPending(t, p, loaded, "primeira evidência")
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeReview := resetCounter(t, state, "review-count")
	// Revisor mantém o bloqueio apesar da evidência: pausa pedindo nova evidência.
	err = runReviewLoopOnce(t, p, reloaded, reloaded.stage("review"))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("evidência insuficiente deveria pausar: %v", err)
	}
	if !strings.Contains(err.Error(), "evidência insuficiente") || !strings.Contains(err.Error(), "aiw evidence") {
		t.Fatalf("mensagem de evidência insuficiente = %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != beforeReview+1 {
		t.Fatalf("review-count = %d; esperado %d", got, beforeReview+1)
	}
	insufficient, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if insufficient.ReviewPending == nil || len(insufficient.ReviewPending.Blockers) != 1 ||
		insufficient.ReviewPending.Blockers[0].Status != ReviewBlockerStatusEvidenceInsufficient {
		t.Fatalf("bloqueio após evidência insuficiente = %+v", insufficient.ReviewPending)
	}
	if len(insufficient.ReviewPending.Evidence) != 1 || !insufficient.ReviewPending.Evidence[0].Applied {
		t.Fatalf("evidência 1 deveria estar Applied=true: %+v", insufficient.ReviewPending.Evidence)
	}
	if insufficient.ReviewProgress == nil || !insufficient.ReviewProgress.AwaitingEvidence || insufficient.ReviewProgress.Round != 1 {
		t.Fatalf("progresso após insuficiente = %+v", insufficient.ReviewProgress)
	}

	// Resume sem evidência nova não chama engine (checkpoint/bloqueio preservados).
	err = runReviewLoopOnce(t, p, insufficient, insufficient.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "aiw evidence") {
		t.Fatalf("resume sem evidência nova = %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != beforeReview+1 {
		t.Fatalf("resume sem evidência não deveria chamar engine: %d", got)
	}

	// Nova evidência muda o digest e é aplicada; revisor aprova e bloqueio sai.
	now := time.Now().UTC()
	diff, err := p.snapshotDiff(insufficient)
	if err != nil {
		t.Fatal(err)
	}
	insufficient.ReviewPending.Blockers[0].Status = ReviewBlockerStatusEvidenceRecorded
	insufficient.ReviewPending.Evidence = append(insufficient.ReviewPending.Evidence, ReviewEvidenceRecord{
		ID: "ev-2", BlockerIDs: []string{"b1"}, Author: "bia", RecordedAt: now,
		DiffHash: ReviewDiffHash(diff), Content: "segunda evidência", Bytes: len("segunda evidência"),
	})
	if err := SaveRun(cfg, insufficient); err != nil {
		t.Fatal(err)
	}
	again, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, again, again.stage("review")); err != nil {
		t.Fatalf("retomada com evidência nova: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != beforeReview+2 {
		t.Fatalf("review-count final = %d; esperado %d", got, beforeReview+2)
	}
	final, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.ReviewPending == nil || len(final.ReviewPending.Blockers) != 0 || len(final.ReviewPending.Evidence) != 2 {
		t.Fatalf("estado final = %+v", final.ReviewPending)
	}
	for _, record := range final.ReviewPending.Evidence {
		if !record.Applied {
			t.Fatalf("evidência deveria estar aplicada: %+v", record)
		}
	}
	prompt := readReviewStateFile(t, state, fmt.Sprintf("review-prompt-%d.txt", beforeReview+2))
	if !strings.Contains(prompt, "Evidência ev-2") || !strings.Contains(prompt, "segunda evidência") {
		t.Fatalf("prompt da evidência nova inesperado:\n%s", prompt)
	}
}

func TestReviewLoopStaleEvidenceAfterDiffChange(t *testing.T) {
	t.Parallel()
	p, cfg, loaded, state := setupPartPendingFixture(t, "run-evidence-stale-parts")
	oldHash := recordEvidenceOnPending(t, p, loaded, "evidência para versão antiga")
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadRun(cfg, loaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforePart1 := callCount(t, state, "review-part-1.md")
	beforePart2 := callCount(t, state, "review-part-2.md")
	beforePart3 := callCount(t, state, "review-part-3.md")
	writeTestFile(t, filepath.Join(reloaded.Worktree, "a", "one.txt"), strings.Repeat("z", 200)+"\n")
	diffAfter, err := p.snapshotDiff(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	newHash := ReviewDiffHash(diffAfter)
	if newHash == oldHash {
		t.Fatal("hash atual deveria diferir do hash registrado")
	}
	if err := runReviewLoopOnce(t, p, reloaded, reloaded.stage("review")); err != nil {
		t.Fatalf("retomada com evidência vencida: %v", err)
	}
	if got := callCount(t, state, "review-part-1.md"); got != beforePart1+1 {
		t.Fatalf("parte 1 chamadas = %d; esperado %d", got, beforePart1+1)
	}
	if got := callCount(t, state, "review-part-2.md"); got != beforePart2 {
		t.Fatalf("parte 2 não deveria chamar engine: %d", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != beforePart3 {
		t.Fatalf("parte 3 não deveria chamar engine: %d", got)
	}
	reused := reviewEventsNamed(t, cfg, reloaded.ID, "review.part.reused")
	for _, event := range reused {
		if event["part"] == float64(1) {
			t.Fatalf("parte 1 não deveria ser reaproveitada com evidência vencida: %+v", event)
		}
	}
	if len(reused) != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2 (partes 2 e 3): %+v", len(reused), reused)
	}
	lastReview := resetCounter(t, state, "review-count")
	if lastReview != 4 {
		t.Fatalf("review-count após retomada = %d; esperado 4 (3 iniciais + parte 1)", lastReview)
	}
	prompt := readReviewStateFile(t, state, fmt.Sprintf("review-prompt-%d.txt", lastReview))
	for _, want := range []string{
		"AVISO: evidência registrada para outra versão do código",
		oldHash,
		newHash,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt da parte afetada sem %q:\n%s", want, prompt)
		}
	}
}

func TestReviewLoopPostEvidenceAtMaxRoundAllowsExtraCorrection(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
if printf '%s' "$1" | grep -q 'correction-round-2.md'; then
  printf 'BLOCKING: file.txt: defeito novo\n' > "$target"
  exit 0
fi
if printf '%s' "$1" | grep -q 'EVIDENCIA ev-1'; then
  printf 'BLOCKING: file.txt: defeito novo\n' > "$target"
  exit 0
fi
printf 'APROVADO\n' > "$target"
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
printf -- '- FIXED [B1]: corrigido\n' > "$target"
printf 'corrigido\n' >> file.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-evidence-extra-round", 10000, 1, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.Status = "paused"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: file.txt: acesso externo necessário", Status: ReviewBlockerStatusEvidenceRecorded, Missing: "rode setup"}},
		Evidence: []ReviewEvidenceRecord{{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now, DiffHash: ReviewDiffHash(diff), Content: "dado", Bytes: 4}},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = runReviewLoopOnce(t, p, loaded, loaded.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "revisão ainda com 1 bloqueio(s) após 2 rodada(s)") {
		t.Fatalf("pausa legada após rodada extra = %v", err)
	}
	if got := resetCounter(t, state, "correct-count"); got != 1 {
		t.Fatalf("corretor deveria rodar 1 vez na rodada extra: %d", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("revisor deveria rodar 2 vezes (pós-evidência + rodada extra): %d", got)
	}
	prompt := readReviewStateFile(t, state, "correct-prompt-1.txt")
	if !strings.Contains(prompt, "[B1] BLOCKING: file.txt: defeito novo") {
		t.Fatalf("correção extra sem bloqueio novo numerado:\n%s", prompt)
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewProgress == nil || after.ReviewProgress.Round != 2 || after.ReviewProgress.Step != ReviewStepReview ||
		after.ReviewProgress.PostEvidence {
		t.Fatalf("progresso após rodada extra = %+v", after.ReviewProgress)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Evidence) != 1 || !after.ReviewPending.Evidence[0].Applied {
		t.Fatalf("pendência após rodada extra = %+v", after.ReviewPending)
	}
	blockers := readReviewWorkFile(t, after, "review-blockers.md")
	if !strings.Contains(blockers, "defeito novo") {
		t.Fatalf("review-blockers.md sem bloqueio da rodada extra:\n%s", blockers)
	}
}

func TestReviewLoopLegacyLimitWithoutEvidenceUnchanged(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'BLOCKING: file.txt: bloqueio legado\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-legacy-limit-no-evidence", 10000, 1, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	run.Status = "paused"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = runReviewLoopOnce(t, p, loaded, loaded.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "revisão ainda com 1 bloqueio(s) após 1 rodada(s)") {
		t.Fatalf("limite legado sem evidência = %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count = %d; esperado 1", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 0 {
		t.Fatalf("correct-count = %d; esperado 0", got)
	}
	if loaded.ReviewPending != nil {
		t.Fatalf("sem evidência não deveria criar pendência: %+v", loaded.ReviewPending)
	}
}

func TestReviewLoopOutOfFormatCorrectionStaysFixable(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'BLOCKING: file.txt: algo\t\n' > "$target"
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'corrigi sem usar o formato determinístico\nNEEDS_CLARIFICATION [B9]: referência fora de faixa\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-out-of-format", 10000, 1, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "revisão ainda com 1 bloqueio(s) após 1 rodada(s)") {
		t.Fatalf("resposta fora do formato deveria seguir o limite legado: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("review-count = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 1 {
		t.Fatalf("correct-count = %d; esperado 1", got)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending != nil {
		t.Fatalf("resposta fora do formato não deveria criar pendência humana: %+v", loaded.ReviewPending)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepReview ||
		len(loaded.ReviewProgress.Blockers) != 1 {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func TestReviewPostEvidenceApprovalDeliversLocal(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'APROVADO\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-evidence-deliver", 10000, 1, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.Status = "paused"
	run.Stage = "review"
	run.stage("review").Status = "pending"
	run.stage("deliver").Status = "pending"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview, AwaitingEvidence: true}
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: file.txt: acesso externo", Status: ReviewBlockerStatusEvidenceRecorded, Missing: "rode setup"}},
		Evidence: []ReviewEvidenceRecord{{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now, DiffHash: ReviewDiffHash(diff), Content: "dado", Bytes: 4}},
	}
	writeReviewWorkFile(t, run, "pr.json", `{"title":"test: evidencia humana","labels":[]}`+"\n")
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.deliver"})
	defer trace.End(nil, nil)
	if err := p.execute(context.Background(), loaded, trace, Options{}, 0); err != nil {
		t.Fatalf("execute pós-evidência: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count = %d; esperado 1", got)
	}
	final, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "succeeded" || final.Stage != "done" || final.PRURL != "" {
		t.Fatalf("run final = status=%q stage=%q pr=%q err=%q", final.Status, final.Stage, final.PRURL, final.Error)
	}
	if final.Delivery == nil || final.Delivery.Status != "merged" {
		t.Fatalf("delivery final = %+v", final.Delivery)
	}
	reviewStage := final.stage("review")
	deliverStage := final.stage("deliver")
	if reviewStage == nil || reviewStage.Status != "done" || deliverStage == nil || deliverStage.Status != "done" {
		t.Fatalf("estágios finais review=%+v deliver=%+v", reviewStage, deliverStage)
	}
	prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
	if !strings.Contains(prompt, "Evidência ev-1") || !strings.Contains(prompt, "dado") {
		t.Fatalf("prompt pós-evidência sem bloco de dado:\n%s", prompt)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.evidence.resumed"); len(events) != 1 {
		t.Fatalf("review.evidence.resumed = %d; esperado 1", len(events))
	}
}

func TestReviewResumeUsesPersistedCorrectionInputsInMixedFlow(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'BLOCKING: file.txt: humano\nBLOCKING: file.txt: corrigível\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-mixed-resume-inputs", 10000, 2, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	// A revisão anterior listava os dois bloqueios; a correção recebeu apenas
	// o corrigível, então o [B1] da resposta pertence ao corrigível.
	writeReviewWorkFile(t, run, "review-round-0.md", "BLOCKING: file.txt: humano\nBLOCKING: file.txt: corrigível\n")
	writeReviewWorkFile(t, run, "correction-round-1.md", "- NEEDS_CLARIFICATION [B1]: agora falta X\n  COMANDO: cmd-x\n")
	run.Status = "paused"
	run.ReviewProgress = &ReviewProgressState{
		Round:            1,
		Step:             ReviewStepReview,
		CorrectionInputs: []string{"BLOCKING: file.txt: corrigível"},
	}
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{
			ID: "b1", Text: "BLOCKING: file.txt: humano", Missing: "falta original",
			SuggestedCommand: "cmd-humano", Status: ReviewBlockerStatusPending, FromRound: 1,
		}},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ReviewProgress.CorrectionInputs) != 1 || loaded.ReviewProgress.CorrectionInputs[0] != "BLOCKING: file.txt: corrigível" {
		t.Fatalf("CorrectionInputs persistidos = %v", loaded.ReviewProgress.CorrectionInputs)
	}
	pauseErr := runReviewLoopOnce(t, p, loaded, loaded.stage("review"))
	if !errors.Is(pauseErr, ErrPaused) {
		t.Fatalf("fluxo misto retomado deveria pausar por pendências humanas: %v", pauseErr)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count = %d; esperado 1", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 0 {
		t.Fatalf("corretor não deveria ser chamado: %d", got)
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Blockers) != 2 {
		t.Fatalf("deveria haver 2 pendências humanas: %+v", after.ReviewPending)
	}
	byText := map[string]ReviewPendingBlocker{}
	for _, blocker := range after.ReviewPending.Blockers {
		byText[blocker.Text] = blocker
	}
	human := byText["BLOCKING: file.txt: humano"]
	fixable := byText["BLOCKING: file.txt: corrigível"]
	if human.ID != "b1" || human.Missing != "falta original" || human.SuggestedCommand != "cmd-humano" {
		t.Fatalf("bloqueio humano original foi sobrescrito: %+v", human)
	}
	if fixable.ID == "" || fixable.ID == "b1" || fixable.Missing != "agora falta X" || fixable.SuggestedCommand != "cmd-x" {
		t.Fatalf("resposta [B1] deveria ter sido atribuída ao corrigível: %+v", fixable)
	}
	for _, want := range []string{"falta original", "agora falta X", "cmd-x"} {
		if !strings.Contains(pauseErr.Error(), want) {
			t.Fatalf("mensagem de pausa sem %q: %v", want, pauseErr)
		}
	}
}

func TestReviewLoopAmbiguousCorrectionStaysFixable(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'BLOCKING: file.txt: mesmo problema\nBLOCKING: file.txt: mesmo problema\n' > "$target"
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'NEEDS_CLARIFICATION: mesmo problema\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-ambiguous-correction", 10000, 1, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "revisão ainda com 2 bloqueio(s) após 1 rodada(s)") {
		t.Fatalf("associação ambígua deveria seguir o limite legado: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("review-count = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 1 {
		t.Fatalf("correct-count = %d; esperado 1", got)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending != nil {
		t.Fatalf("associação ambígua não deveria criar pendência: %+v", loaded.ReviewPending)
	}
}
