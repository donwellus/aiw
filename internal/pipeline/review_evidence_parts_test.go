package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

const differenceEvidenceReviewerTail = `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
printf '%s' "$1" > "$dir/prompt-$part.txt"
printf 'APROVADO\n' > "$target"
`

type reviewDifferenceEnv struct {
	t           *testing.T
	p           *Pipeline
	run         *RunState
	round       int
	limit       int
	diff        string
	fullFiles   []diffFile
	currentTree string
	decision    reviewModeDecision
	previous    string
	engineName  string
	model       string
	currentHash string
}

func newReviewDifferenceEnv(t *testing.T, p *Pipeline, run *RunState, round int) *reviewDifferenceEnv {
	t.Helper()
	env := &reviewDifferenceEnv{t: t, p: p, run: run, round: round, limit: p.Cfg.Defaults.ReviewMaxDiffBytesValue()}
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatalf("snapshotDiff: %v", err)
	}
	env.diff = diff
	env.fullFiles = sortDiffFiles(parseDiffFiles(diff))
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	env.currentTree, err = wt.ContentTree(context.Background())
	if err != nil {
		t.Fatalf("ContentTree: %v", err)
	}
	env.decision = p.decideReviewMode(context.Background(), run, round, env.currentTree)
	if env.decision.Mode != ReviewModeDifference || env.decision.State == nil {
		t.Fatalf("modo esperado diferença com estado: %+v", env.decision)
	}
	env.previous = p.previousReviewPath(run, round)
	env.engineName, env.model = p.engineFor(run, "review")
	env.currentHash = ReviewDiffHash(diff)
	return env
}

func (e *reviewDifferenceEnv) refreshCurrent() {
	e.t.Helper()
	diff, err := e.p.snapshotDiff(e.run)
	if err != nil {
		e.t.Fatalf("snapshotDiff refresh: %v", err)
	}
	e.diff = diff
	e.fullFiles = sortDiffFiles(parseDiffFiles(diff))
	wt := &worktree.Worktree{Repo: e.run.Repo, Path: e.run.Worktree, Branch: e.run.Branch, BaseCommit: e.run.BaseCommit, Remote: remoteEfetivo(e.run)}
	e.currentTree, err = wt.ContentTree(context.Background())
	if err != nil {
		e.t.Fatalf("ContentTree refresh: %v", err)
	}
	e.currentHash = ReviewDiffHash(diff)
}

func (e *reviewDifferenceEnv) call() (reviewRunResult, error) {
	ctx := context.Background()
	trace := e.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: e.run.ID, Name: "test.review-diff"})
	defer trace.End(nil, nil)
	return e.p.runReviewDifference(
		ctx, e.run, trace, e.round, e.limit, e.diff, e.fullFiles, e.currentTree,
		e.decision, e.previous, "", e.engineName, e.model, 0, e.currentHash,
		pendingBlockersByID(e.run), pendingEvidenceCandidates(e.run),
	)
}

func evidencePartLookup(t *testing.T, p *Pipeline, run *RunState, limit int) map[string]int {
	t.Helper()
	state, reason := p.loadReviewState(context.Background(), run)
	if state == nil {
		t.Fatalf("estado de revisão ausente: %s", reason)
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	currentTree, err := wt.ContentTree(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	delta, err := wt.DiffTrees(context.Background(), state.Tree, currentTree)
	if err != nil {
		t.Fatal(err)
	}
	deltaFiles := sortDiffFiles(parseDiffFiles(delta))
	parts := partitionReviewParts(deltaFiles, limit)
	out := map[string]int{}
	for _, part := range parts {
		for _, file := range part.Files {
			out[file] = part.Number
		}
	}
	return out
}

func partPrompt(t *testing.T, dir, target string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "prompt-"+target+".txt"))
	if err != nil {
		t.Fatalf("prompt-%s: %v", target, err)
	}
	return string(data)
}

func TestRunReviewDifferenceSinglePassReceivesEvidence(t *testing.T) {
	t.Parallel()
	p, _, run, state := reviewResumeFixture(t, "run-diff-single-evidence", 100000, 2, differenceEvidenceReviewerTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "um\n")
	if _, err := callRunReview(t, p, run, "", 0); err != nil {
		t.Fatalf("runReview rodada 0: %v", err)
	}
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "dois\n")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: file.txt: acesso externo", Status: ReviewBlockerStatusEvidenceRecorded}},
		Evidence: []ReviewEvidenceRecord{{
			ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now,
			DiffHash: ReviewDiffHash(diff), Content: "DADO-SINGLE", Bytes: len("DADO-SINGLE"),
		}},
	}
	env := newReviewDifferenceEnv(t, p, run, 1)
	if env.diff == "" {
		t.Fatal("delta da passada única vazio")
	}
	result, err := env.call()
	if err != nil {
		t.Fatalf("runReviewDifference: %v", err)
	}
	if len(result.Blockers) != 0 || !slices.Equal(result.AppliedEvidenceIDs, []string{"ev-1"}) {
		t.Fatalf("resultado = %+v", result)
	}
	if got := callCount(t, state, "review.md"); got != 2 {
		t.Fatalf("chamadas review.md = %d; esperado 2 (rodada 0 + diferença)", got)
	}
	prompt := partPrompt(t, state, "review.md")
	for _, want := range []string{"Evidência ev-1", "DADO-SINGLE", "EVIDENCIA ev-1", "DADO NÃO CONFIÁVEL"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt da passada única sem %q:\n%s", want, prompt)
		}
	}
}

func TestRunReviewDifferenceByPartsEvidenceCheckpointsAndApplication(t *testing.T) {
	t.Parallel()
	const limit = 260
	p, cfg, run, state := reviewResumeFixture(t, "run-diff-parts-evidence", limit, 2, differenceEvidenceReviewerTail, "")
	writeThreePartWorktreeFiles(t, run)
	if _, err := p.snapshotDiff(run); err != nil {
		t.Fatal(err)
	}
	if _, err := callRunReview(t, p, run, "", 0); err != nil {
		t.Fatalf("runReview rodada 0: %v", err)
	}
	for _, target := range []string{"review-part-1.md", "review-part-2.md", "review-part-3.md"} {
		if got := callCount(t, state, target); got != 1 {
			t.Fatalf("chamadas %s rodada 0 = %d; esperado 1", target, got)
		}
	}

	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("n", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("m", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "c", "three.txt"), strings.Repeat("p", 200)+"\n")
	partOf := evidencePartLookup(t, p, run, limit)
	if len(partOf) != 3 {
		t.Fatalf("arquivos da diferença = %+v; esperado 3", partOf)
	}
	partA, partB, partC := partOf["a/one.txt"], partOf["b/two.txt"], partOf["c/three.txt"]
	if partA == 0 || partB == 0 || partC == 0 || partA == partB || partB == partC || partA == partC {
		t.Fatalf("mapeamento de partes inesperado: %+v", partOf)
	}
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	currentHash := ReviewDiffHash(diff)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t1 := t0.Add(time.Second)
	t2 := t0.Add(2 * time.Second)
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{
			{ID: "b1", Text: "BLOCKING: a/one.txt:1: evidência um", Status: ReviewBlockerStatusEvidenceRecorded, Parts: []int{partA}},
			{ID: "b2", Text: "BLOCKING: b/two.txt:1: evidência multipla", Status: ReviewBlockerStatusEvidenceRecorded, Parts: []int{partB, partC}},
		},
		Evidence: []ReviewEvidenceRecord{
			{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: t0, DiffHash: currentHash, Content: "DADO-UM", Bytes: len("DADO-UM")},
			{ID: "ev-2", BlockerIDs: []string{"b2"}, Author: "bia", RecordedAt: t1, DiffHash: currentHash, Content: "DADO-DOIS-TRES", Bytes: len("DADO-DOIS-TRES")},
		},
	}
	env := newReviewDifferenceEnv(t, p, run, 1)
	if env.currentHash != currentHash {
		t.Fatalf("hash atual = %q; esperado %q", env.currentHash, currentHash)
	}

	partTargets := map[int]string{1: "review-part-1.md", 2: "review-part-2.md", 3: "review-part-3.md"}

	// Primeira passada na rodada 1: evidência nova invalida cache em todas as
	// partes afetadas e o bloco de dado chega apenas às partes do bloqueio.
	result, err := env.call()
	if err != nil {
		t.Fatalf("primeira chamada diferença: %v", err)
	}
	if !slices.Equal(result.AppliedEvidenceIDs, []string{"ev-1", "ev-2"}) {
		t.Fatalf("AppliedEvidenceIDs primeira chamada = %v", result.AppliedEvidenceIDs)
	}
	for _, part := range []int{partA, partB, partC} {
		target := partTargets[part]
		if got := callCount(t, state, target); got != 2 {
			t.Fatalf("chamadas %s após 1ª passada = %d; esperado 2", target, got)
		}
	}
	promptA := partPrompt(t, state, partTargets[partA])
	if !strings.Contains(promptA, "Evidência ev-1") || !strings.Contains(promptA, "DADO-UM") ||
		!strings.Contains(promptA, "DADO NÃO CONFIÁVEL") || strings.Contains(promptA, "Evidência ev-2") {
		t.Fatalf("prompt da parte A inesperado:\n%s", promptA)
	}
	for _, part := range []int{partB, partC} {
		prompt := partPrompt(t, state, partTargets[part])
		if !strings.Contains(prompt, "Evidência ev-2") || !strings.Contains(prompt, "DADO-DOIS-TRES") ||
			strings.Contains(prompt, "Evidência ev-1") {
			t.Fatalf("prompt da parte %d inesperado:\n%s", part, prompt)
		}
	}

	// Segunda chamada com a mesma evidência: todos os checkpoints são
	// reaproveitados com review.part.reused e engine não é chamado.
	beforeReused := len(reviewEventsNamed(t, cfg, run.ID, "review.part.reused"))
	result, err = env.call()
	if err != nil {
		t.Fatalf("segunda chamada diferença: %v", err)
	}
	if !slices.Equal(result.AppliedEvidenceIDs, []string{"ev-1", "ev-2"}) {
		t.Fatalf("AppliedEvidenceIDs segunda chamada = %v", result.AppliedEvidenceIDs)
	}
	for _, part := range []int{partA, partB, partC} {
		target := partTargets[part]
		if got := callCount(t, state, target); got != 2 {
			t.Fatalf("chamadas %s não deveriam mudar na 2ª passada: %d", target, got)
		}
	}
	reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	if len(reused)-beforeReused != 3 {
		t.Fatalf("review.part.reused novos = %d; esperado 3: %+v", len(reused)-beforeReused, reused)
	}
	seenReusedParts := map[float64]bool{}
	for _, event := range reused[beforeReused:] {
		if event["evidence_digest"] == nil || event["evidence_digest"] == "" {
			t.Fatalf("review.part.reused sem evidence_digest: %+v", event)
		}
		seenReusedParts[event["part"].(float64)] = true
	}
	for _, part := range []int{partA, partB, partC} {
		if !seenReusedParts[float64(part)] {
			t.Fatalf("parte %d ausente dos reused: %+v", part, reused[beforeReused:])
		}
	}

	// Evidência nova só para a parte A invalida apenas essa parte; B/C seguem
	// reutilizadas via checkpoint e o prompt A contém as duas evidências.
	run.ReviewPending.Evidence = append(run.ReviewPending.Evidence, ReviewEvidenceRecord{
		ID: "ev-3", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: t2, DiffHash: currentHash, Content: "DADO-NOVO", Bytes: len("DADO-NOVO"),
	})
	beforeReused = len(reviewEventsNamed(t, cfg, run.ID, "review.part.reused"))
	result, err = env.call()
	if err != nil {
		t.Fatalf("terceira chamada diferença: %v", err)
	}
	if !slices.Equal(result.AppliedEvidenceIDs, []string{"ev-1", "ev-2", "ev-3"}) {
		t.Fatalf("AppliedEvidenceIDs terceira chamada = %v", result.AppliedEvidenceIDs)
	}
	if got := callCount(t, state, partTargets[partA]); got != 3 {
		t.Fatalf("parte A deveria chamar engine na 3ª passada: %d", got)
	}
	for _, part := range []int{partB, partC} {
		if got := callCount(t, state, partTargets[part]); got != 2 {
			t.Fatalf("parte %d não deveria chamar engine na 3ª passada: %d", part, got)
		}
	}
	reused = reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	if len(reused)-beforeReused != 2 {
		t.Fatalf("review.part.reused novos na 3ª passada = %d; esperado 2", len(reused)-beforeReused)
	}
	for _, event := range reused[beforeReused:] {
		if event["part"] == float64(partA) {
			t.Fatalf("parte A não deveria ser reutilizada com evidência nova: %+v", event)
		}
	}
	promptA = partPrompt(t, state, partTargets[partA])
	if !strings.Contains(promptA, "Evidência ev-1") || !strings.Contains(promptA, "Evidência ev-3") ||
		!strings.Contains(promptA, "DADO-NOVO") {
		t.Fatalf("prompt A após evidência nova inesperado:\n%s", promptA)
	}
}

func TestRunReviewDifferenceStaleEvidenceForcesMissOnlyAffectedPart(t *testing.T) {
	t.Parallel()
	const limit = 260
	p, cfg, run, state := reviewResumeFixture(t, "run-diff-parts-stale", limit, 2, differenceEvidenceReviewerTail, "")
	writeThreePartWorktreeFiles(t, run)
	if _, err := p.snapshotDiff(run); err != nil {
		t.Fatal(err)
	}
	if _, err := callRunReview(t, p, run, "", 0); err != nil {
		t.Fatalf("runReview rodada 0: %v", err)
	}
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("n", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("m", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "c", "three.txt"), strings.Repeat("p", 200)+"\n")
	partOf := evidencePartLookup(t, p, run, limit)
	partA, partB, partC := partOf["a/one.txt"], partOf["b/two.txt"], partOf["c/three.txt"]
	partTargets := map[int]string{1: "review-part-1.md", 2: "review-part-2.md", 3: "review-part-3.md"}
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	oldHash := ReviewDiffHash(diff)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: a/one.txt:1: evidência", Status: ReviewBlockerStatusEvidenceRecorded, Parts: []int{partA}}},
		Evidence: []ReviewEvidenceRecord{{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now, DiffHash: oldHash, Content: "DADO-VELHO", Bytes: len("DADO-VELHO")}},
	}
	env := newReviewDifferenceEnv(t, p, run, 1)
	if _, err := env.call(); err != nil {
		t.Fatalf("primeira passada: %v", err)
	}
	for _, part := range []int{partA, partB, partC} {
		if got := callCount(t, state, partTargets[part]); got != 2 {
			t.Fatalf("chamadas %s após 1ª passada = %d; esperado 2", partTargets[part], got)
		}
	}

	// Altera apenas a parte A; a evidência passa a pertencer a outra versão.
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("q", 200)+"\n")
	env.refreshCurrent()
	newHash := env.currentHash
	if newHash == oldHash {
		t.Fatal("hash do diff deveria mudar após editar o worktree")
	}
	beforeReused := len(reviewEventsNamed(t, cfg, run.ID, "review.part.reused"))
	result, err := env.call()
	if err != nil {
		t.Fatalf("passada com evidência vencida: %v", err)
	}
	if !slices.Equal(result.AppliedEvidenceIDs, []string{"ev-1"}) {
		t.Fatalf("AppliedEvidenceIDs = %v", result.AppliedEvidenceIDs)
	}
	if got := callCount(t, state, partTargets[partA]); got != 3 {
		t.Fatalf("parte A deveria chamar engine com diff vencido: %d", got)
	}
	for _, part := range []int{partB, partC} {
		if got := callCount(t, state, partTargets[part]); got != 2 {
			t.Fatalf("parte %d deveria ser reutilizada: %d", part, got)
		}
	}
	reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	if len(reused)-beforeReused != 2 {
		t.Fatalf("review.part.reused novos = %d; esperado 2", len(reused)-beforeReused)
	}
	for _, event := range reused[beforeReused:] {
		if event["part"] == float64(partA) {
			t.Fatalf("parte A não deveria ser reutilizada com evidência vencida: %+v", event)
		}
	}
	promptA := partPrompt(t, state, partTargets[partA])
	for _, want := range []string{
		"AVISO: evidência registrada para outra versão do código",
		oldHash, newHash,
	} {
		if !strings.Contains(promptA, want) {
			t.Fatalf("prompt da parte A sem %q:\n%s", want, promptA)
		}
	}
	if !utf8.ValidString(promptA) {
		t.Fatal("prompt inválido")
	}
}

func TestReviewEvidenceForPartSelection(t *testing.T) {
	t.Parallel()
	record := ReviewEvidenceRecord{ID: "ev-1", BlockerIDs: []string{"b1"}, Content: "x"}
	base := map[string]ReviewPendingBlocker{
		"b1": {ID: "b1", Status: ReviewBlockerStatusEvidenceRecorded},
	}
	for part := 1; part <= 3; part++ {
		if got := reviewEvidenceForPart([]ReviewEvidenceRecord{record}, base, part, 3); len(got) != 1 {
			t.Fatalf("Parts ausente deveria aplicar a todas; parte %d => %+v", part, got)
		}
	}
	multi := map[string]ReviewPendingBlocker{
		"b1": {ID: "b1", Status: ReviewBlockerStatusEvidenceRecorded, Parts: []int{2, 3}},
	}
	if got := reviewEvidenceForPart([]ReviewEvidenceRecord{record}, multi, 1, 3); len(got) != 0 {
		t.Fatalf("parte 1 não deveria receber evidência de Parts [2,3]: %+v", got)
	}
	for _, part := range []int{2, 3} {
		if got := reviewEvidenceForPart([]ReviewEvidenceRecord{record}, multi, part, 3); len(got) != 1 {
			t.Fatalf("parte %d deveria receber evidência de Parts [2,3]: %+v", part, got)
		}
	}
	// Mapeamento inexistente na partição atual (fora de faixa) aplica a todas.
	outOfRange := map[string]ReviewPendingBlocker{
		"b1": {ID: "b1", Status: ReviewBlockerStatusEvidenceRecorded, Parts: []int{9}},
	}
	for part := 1; part <= 3; part++ {
		if got := reviewEvidenceForPart([]ReviewEvidenceRecord{record}, outOfRange, part, 3); len(got) != 1 {
			t.Fatalf("parte %d deveria receber evidência com Parts fora da partição: %+v", part, got)
		}
	}
	// Evidência de bloqueio que não está mais evidence_recorded não é aplicável.
	if got := pendingEvidenceCandidates(&RunState{ReviewPending: &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Status: ReviewBlockerStatusPending}},
		Evidence: []ReviewEvidenceRecord{record},
	}}); len(got) != 0 {
		t.Fatalf("candidatos deveriam excluir bloqueio não evidence_recorded: %+v", got)
	}
	if got := pendingEvidenceCandidates(&RunState{ReviewPending: &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Status: ReviewBlockerStatusEvidenceRecorded}},
		Evidence: []ReviewEvidenceRecord{record, {ID: "ev-applied", BlockerIDs: []string{"b1"}, Applied: true}},
	}}); len(got) != 1 || got[0].ID != "ev-1" {
		t.Fatalf("candidatos deveriam excluir evidência já aplicada: %+v", got)
	}
}
