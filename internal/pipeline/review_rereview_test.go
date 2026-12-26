package pipeline

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func reviewModeEventsForRound(t *testing.T, cfg *config.Config, runID string, round int) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, event := range reviewEventsNamed(t, cfg, runID, "review.mode") {
		if event["round"] == float64(round) {
			out = append(out, event)
		}
	}
	return out
}

func eventReasons(event map[string]any) []string {
	raw, _ := event["reasons"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func TestReviewRereviewOnlyChangedFileOfSeveral(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
case "$part" in
  review-part-1.md) printf 'BLOCKING: a/one.txt:1: corrigir um\n' > "$target" ;;
  review-part-2.md) printf 'BLOCKING: b/two.txt:1: corrigir dois\n' > "$target" ;;
  review-part-3.md) printf 'BLOCKING: c/three.txt:1: corrigir tres\n' > "$target" ;;
  *) printf 'APROVADO\n' > "$target" ;;
esac
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste %s\n' "$(basename "$target")" > "$target"
printf '%s\n' '` + strings.Repeat("n", 200) + `' > a/one.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-rereview-one-file", 260, 2, reviewTail, correctTail)
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	if got := callCount(t, state, "review-part-1.md"); got != 2 {
		t.Fatalf("parte 1 chamada %d vez(es); esperado 2 (rodada 0 + diferença)", got)
	}
	for _, unchanged := range []string{"review-part-2.md", "review-part-3.md"} {
		if got := callCount(t, state, unchanged); got != 1 {
			t.Fatalf("%s chamada %d vez(es); esperado 1 (só rodada 0)", unchanged, got)
		}
	}
	if got := callCount(t, state, "review-verify.md"); got != 1 {
		t.Fatalf("verificação dedicada chamada %d vez(es); esperado 1", got)
	}
	delta := readReviewWorkFile(t, run, ReviewDiffFile)
	if !strings.Contains(delta, "diff --git a/a/one.txt b/a/one.txt") {
		t.Fatalf("diferença sem a/one.txt:\n%s", delta)
	}
	for _, unchanged := range []string{"b/two.txt", "c/three.txt"} {
		if strings.Contains(delta, unchanged) {
			t.Fatalf("diferença não deveria conter %s:\n%s", unchanged, delta)
		}
	}
	partPrompt := readReviewStateFile(t, state, "review-prompt-4.txt")
	for _, want := range []string{
		"Diferença inline omitida",
		"Leia a diferença real em " + p.workArtifact(run, ReviewDiffFile),
		"Revisão anterior (bloqueios): " + p.workArtifact(run, "review-round-0.md"),
		"BLOCKING: b/two.txt:1: corrigir dois",
		"BLOCKING: c/three.txt:1: corrigir tres",
		"- b/two.txt",
		"- c/three.txt",
	} {
		if !strings.Contains(partPrompt, want) {
			t.Fatalf("prompt da parte da diferença sem %q:\n%s", want, partPrompt)
		}
	}
	for _, notWant := range []string{
		"diff --git a/b/two.txt",
		"diff --git a/c/three.txt",
	} {
		if strings.Contains(partPrompt, notWant) {
			t.Fatalf("prompt da parte da diferença não deveria conter %q:\n%s", notWant, partPrompt)
		}
	}
	verifyPrompt := readReviewStateFile(t, state, "review-prompt-5.txt")
	for _, want := range []string{
		"Modo da revisão: verificacao",
		"BLOCKING: b/two.txt:1: corrigir dois",
		"BLOCKING: c/three.txt:1: corrigir tres",
		"Revisão anterior (bloqueios): " + p.workArtifact(run, "review-round-0.md"),
	} {
		if !strings.Contains(verifyPrompt, want) {
			t.Fatalf("prompt de verificação sem %q:\n%s", want, verifyPrompt)
		}
	}
	if strings.Contains(verifyPrompt, "BLOCKING: a/one.txt") {
		t.Fatalf("verificação não deveria reconferir bloqueio coberto pela diferença:\n%s", verifyPrompt)
	}
	review := readReviewWorkFile(t, run, "review.md")
	for _, want := range []string{
		"APROVADO",
		"| a/one.txt | 1 |",
		"| b/two.txt | anterior |",
		"| c/three.txt | anterior |",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("review.md sem %q:\n%s", want, review)
		}
	}
	modeEvents := reviewModeEventsForRound(t, cfg, run.ID, 1)
	if len(modeEvents) == 0 {
		t.Fatal("evento review.mode da rodada 1 ausente")
	}
	event := modeEvents[len(modeEvents)-1]
	if event["mode"] != ReviewModeDifference || !slices.Equal(eventReasons(event), []string{reviewReasonValidState}) {
		t.Fatalf("evento review.mode inesperado: %+v", event)
	}
	if event["previous_round"] != float64(0) || event["previous_tree"] == "" || event["current_tree"] == "" || event["previous_tree"] == event["current_tree"] {
		t.Fatalf("evento review.mode sem contexto de árvores/rodada: %+v", event)
	}
}

func TestReviewRereviewDifferenceIncludesCreationAndDeletion(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
if [ "$part" = "review-part-1.md" ]; then
  printf 'BLOCKING: a_old.txt:1: corrigir antigo\n' > "$target"
else
  printf 'BLOCKING: z_keep.txt:1: corrigir mantido\n' > "$target"
fi
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste %s\n' "$(basename "$target")" > "$target"
rm -f a_old.txt
printf '%s\n' '` + strings.Repeat("m", 200) + `' > m_new.txt
`
	p, _, run, state := reviewResumeFixture(t, "run-rereview-create-delete", 150, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "a_old.txt"), strings.Repeat("a", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "z_keep.txt"), strings.Repeat("z", 200)+"\n")
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	delta := readReviewWorkFile(t, run, ReviewDiffFile)
	for _, want := range []string{
		"deleted file mode",
		"a/a_old.txt",
		"new file mode",
		"b/m_new.txt",
	} {
		if !strings.Contains(delta, want) {
			t.Fatalf("diferença sem %q:\n%s", want, delta)
		}
	}
	if strings.Contains(delta, "z_keep.txt") {
		t.Fatalf("diferença não deveria conter arquivo não tocado:\n%s", delta)
	}
	firstDeltaPrompt := readReviewStateFile(t, state, "review-prompt-3.txt")
	if !strings.Contains(firstDeltaPrompt, "a_old.txt") || !strings.Contains(firstDeltaPrompt, "| a_old.txt | 0 | 1 | não |") {
		t.Fatalf("prompt da parte de remoção sem arquivo/índice:\n%s", firstDeltaPrompt)
	}
	secondDeltaPrompt := readReviewStateFile(t, state, "review-prompt-4.txt")
	if !strings.Contains(secondDeltaPrompt, "m_new.txt") || !strings.Contains(secondDeltaPrompt, "| m_new.txt | 1 | 0 | não |") {
		t.Fatalf("prompt da parte de criação sem arquivo/índice:\n%s", secondDeltaPrompt)
	}
	review := readReviewWorkFile(t, run, "review.md")
	for _, want := range []string{
		"APROVADO",
		"| a_old.txt | 1 |",
		"| m_new.txt | 2 |",
		"| z_keep.txt | anterior |",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("review.md sem %q:\n%s", want, review)
		}
	}
}

func TestReviewRereviewUntouchedPreviousBlockerStillBlocks(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  if [ "$part" = "review-verify.md" ]; then
    printf 'BLOCKING: b/two.txt:1: ainda bloqueado\n' > "$target"
  else
    printf 'APROVADO\n' > "$target"
  fi
  exit 0
fi
if [ "$part" = "review-part-1.md" ]; then
  printf 'BLOCKING: a/one.txt:1: corrigir um\n' > "$target"
else
  printf 'BLOCKING: b/two.txt:1: corrigir dois\n' > "$target"
fi
`
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste %s\n' "$(basename "$target")" > "$target"
printf '%s\n' '` + strings.Repeat("n", 200) + `' > a/one.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-rereview-untouched-blocker", 260, 1, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("x", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("y", 200)+"\n")
	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "1 bloqueio(s) após 1 rodada(s)") {
		t.Fatalf("erro da rodada bloqueada = %v", err)
	}
	if got := callCount(t, state, "review-verify.md"); got != 1 {
		t.Fatalf("verificação dedicada chamada %d vez(es); esperado 1", got)
	}
	verifyPrompt := readReviewStateFile(t, state, "review-prompt-4.txt")
	for _, want := range []string{
		"Modo da revisão: verificacao",
		"BLOCKING: b/two.txt:1: corrigir dois",
		"Revisão anterior (bloqueios): " + p.workArtifact(run, "review-round-0.md"),
	} {
		if !strings.Contains(verifyPrompt, want) {
			t.Fatalf("prompt de verificação sem %q:\n%s", want, verifyPrompt)
		}
	}
	round1 := readReviewWorkFile(t, run, "review-round-1.md")
	if blockers := parseBlocking(round1); !slices.Equal(blockers, []string{"BLOCKING: b/two.txt:1: ainda bloqueado"}) {
		t.Fatalf("bloqueios da rodada 1 = %v\n%s", blockers, round1)
	}
	if strings.Contains(round1, "APROVADO\n") || !strings.Contains(round1, "| b/two.txt | anterior |") {
		t.Fatalf("review-round-1 inesperado:\n%s", round1)
	}
	events := reviewModeEventsForRound(t, cfg, run.ID, 1)
	if len(events) == 0 || events[0]["mode"] != ReviewModeDifference {
		t.Fatalf("evento review.mode da rodada 1 inesperado: %+v", events)
	}
}

func TestReviewRereviewManualEditWhilePausedIsReviewed(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'APROVADO\n' > "$target"
else
  printf 'BLOCKING: a/one.txt:1: corrigir\n' > "$target"
fi
`
	correctTail := `if [ "$n" -eq 1 ]; then
  exit 1
fi
target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste manual %s\n' "$(basename "$target")" > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-rereview-manual-edit", 100000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("x", 60)+"\n")
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na correção")
	}
	if _, err := os.Stat(reviewStateWorkPath(run)); err != nil {
		t.Fatalf("estado da rodada 0 deveria existir antes da pausa: %v", err)
	}
	const manualMarker = "EDICAO-MANUAL-DURANTE-PAUSA"
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), manualMarker+strings.Repeat("z", 60)+"\n")
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada: %v", err)
	}
	delta := readReviewWorkFile(t, loaded, ReviewDiffFile)
	if !strings.Contains(delta, manualMarker) || !strings.Contains(delta, "a/one.txt") {
		t.Fatalf("diferença da retomada sem edição manual:\n%s", delta)
	}
	prompt := readReviewStateFile(t, state, "review-prompt-2.txt")
	for _, want := range []string{manualMarker, "a/one.txt", p.workArtifact(loaded, ReviewDiffFile)} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt da retomada sem %q:\n%s", want, prompt)
		}
	}
	if got := readReviewWorkFile(t, loaded, "review-round-1.md"); !strings.HasPrefix(got, "APROVADO\n") {
		t.Fatalf("review-round-1 inesperado:\n%s", got)
	}
	events := reviewModeEventsForRound(t, cfg, run.ID, 1)
	if len(events) == 0 || events[0]["mode"] != ReviewModeDifference {
		t.Fatalf("evento review.mode da retomada inesperado: %+v", events)
	}
}

func TestReviewFallbacksEmitCompleteWithReasons(t *testing.T) {
	t.Parallel()
	approveTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'APROVADO\n' > "$target"
`
	cases := []struct {
		name      string
		mutate    func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState)
		wantCause string
		check     func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState, reasons []string)
	}{
		{
			name: "estado ausente",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				for _, path := range []string{reviewStateWorkPath(run), filepath.Join(p.runDir(run), ReviewStateFile)} {
					if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				}
			},
			wantCause: reviewReasonNoState,
		},
		{
			name: "estado corrompido",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				writeReviewWorkFile(t, run, ReviewStateFile, `{"version":1`)
			},
			wantCause: reviewReasonInvalidState,
		},
		{
			name: "base alterada",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				run.BaseCommit = "0000000000000000000000000000000000000000"
			},
			wantCause: reviewReasonBaseChanged,
		},
		{
			name: "spec alterada",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				writeReviewWorkFile(t, run, "spec.md", "spec atualizada\n")
			},
			wantCause: reviewReasonSpecChanged,
		},
		{
			name: "plano alterado",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				writeReviewWorkFile(t, run, "plan.md", "plano atualizado\n")
			},
			wantCause: reviewReasonPlanChanged,
		},
		{
			name: "refine",
			mutate: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState) {
				for _, path := range []string{reviewStateWorkPath(run), filepath.Join(p.runDir(run), ReviewStateFile)} {
					if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				}
				for _, path := range []string{
					reviewStateInvalidatedWorkPath(run),
					filepath.Join(p.runDir(run), ReviewStateInvalidatedFile),
				} {
					writeTestFile(t, path, `{"reason":"refine"}`+"\n")
				}
			},
			wantCause: reviewReasonRefine,
			check: func(t *testing.T, cfg *config.Config, p *Pipeline, run *RunState, reasons []string) {
				for _, path := range []string{
					reviewStateInvalidatedWorkPath(run),
					filepath.Join(p.runDir(run), ReviewStateInvalidatedFile),
				} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("marcador de refine deveria sumir após revisão completa: %s (%v)", path, err)
					}
				}
				state, reason := p.loadReviewState(t.Context(), run)
				if state == nil || reason != "" || state.Round != 1 {
					t.Fatalf("estado após revisão completa com refine = %+v, %q", state, reason)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, cfg, run, _ := reviewResumeFixture(t, "run-fallback-"+strings.ReplaceAll(tc.name, " ", "-"), 100000, 2, approveTail, "")
			if _, err := callRunReview(t, p, run, "", 0); err != nil {
				t.Fatalf("runReview rodada 0: %v", err)
			}
			tc.mutate(t, cfg, p, run)
			if _, err := callRunReview(t, p, run, "", 1); err != nil {
				t.Fatalf("runReview rodada 1: %v", err)
			}
			events := reviewModeEventsForRound(t, cfg, run.ID, 1)
			if len(events) == 0 {
				t.Fatal("evento review.mode da rodada 1 ausente")
			}
			event := events[len(events)-1]
			reasons := eventReasons(event)
			if event["mode"] != ReviewModeComplete || !slices.Contains(reasons, tc.wantCause) {
				t.Fatalf("evento review.mode = %+v; esperado completa com %q", event, tc.wantCause)
			}
			if tc.name == "estado ausente" {
				round0 := reviewModeEventsForRound(t, cfg, run.ID, 0)
				if len(round0) == 0 || round0[0]["mode"] != ReviewModeComplete ||
					!slices.Equal(eventReasons(round0[0]), []string{reviewReasonNoState}) {
					t.Fatalf("evento review.mode da rodada 0 inesperado: %+v", round0)
				}
			}
			if tc.check != nil {
				tc.check(t, cfg, p, run, reasons)
			}
		})
	}
}

func TestReviewEmptyDifferenceSkipsEngineUnlessPreviousBlocker(t *testing.T) {
	t.Parallel()
	approveTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-$(basename "$target")"
printf 'APROVADO\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-rereview-empty-diff", 100000, 2, approveTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("x", 60)+"\n")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	if diff == "" {
		t.Fatal("diff inicial vazio")
	}
	if _, err := callRunReview(t, p, run, "", 0); err != nil {
		t.Fatalf("runReview rodada 0: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("chamadas rodada 0 = %d; esperado 1", got)
	}
	round1, err := callRunReview(t, p, run, "", 1)
	if err != nil {
		t.Fatalf("runReview rodada 1: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("diferença vazia sem bloqueios não deveria chamar engine; chamadas = %d", got)
	}
	if !strings.HasPrefix(round1, "APROVADO\n") || !strings.Contains(round1, "| a/one.txt | anterior |") {
		t.Fatalf("saída de diferença vazia inesperada:\n%s", round1)
	}
	events := reviewModeEventsForRound(t, cfg, run.ID, 1)
	if len(events) == 0 || events[0]["mode"] != ReviewModeDifference {
		t.Fatalf("evento review.mode da diferença vazia inesperado: %+v", events)
	}
}

func TestReviewRereviewResumeReusesCompletedParts(t *testing.T) {
	t.Parallel()
	tail := func(failPart string) string {
		failBlock := ""
		if failPart != "" {
			failBlock = "if [ \"$round1\" = 1 ] && [ \"$part\" = \"" + failPart + "\" ] && [ ! -f \"$dir/fail-used\" ]; then\n  touch \"$dir/fail-used\"\n  exit 1\nfi\n"
		}
		return `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
round1=0
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then round1=1; fi
printf 'call\n' >> "$dir/calls-$part"
` + failBlock + `printf 'APROVADO\n' > "$target"
`
	}
	setup := func(t *testing.T, runID, failPart string) (*Pipeline, *config.Config, *RunState, string) {
		t.Helper()
		p, cfg, run, state := reviewResumeFixture(t, runID, 260, 2, tail(failPart), "")
		writeThreePartWorktreeFiles(t, run)
		if _, err := p.snapshotDiff(run); err != nil {
			t.Fatal(err)
		}
		if _, err := callRunReview(t, p, run, "", 0); err != nil {
			t.Fatalf("runReview rodada 0: %v", err)
		}
		for _, path := range []string{"a/one.txt", "b/two.txt", "c/three.txt"} {
			writeTestFile(t, filepath.Join(run.Worktree, path), strings.Repeat("n", 200)+"\n")
		}
		return p, cfg, run, state
	}

	baseline, _, baselineRun, _ := setup(t, "run-rereview-resume-baseline", "")
	if _, err := callRunReview(t, baseline, baselineRun, "", 1); err != nil {
		t.Fatalf("baseline rodada 1: %v", err)
	}
	baselineReview := readReviewWorkFile(t, baselineRun, "review.md")

	p, cfg, run, state := setup(t, "run-rereview-resume-interrupt", "review-part-2.md")
	if _, err := callRunReview(t, p, run, "", 1); err == nil {
		t.Fatal("primeira tentativa da rodada 1 deveria falhar na parte 2")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callRunReview(t, p, loaded, "", 1); err != nil {
		t.Fatalf("retomada rodada 1: %v", err)
	}
	if got := callCount(t, state, "review-part-1.md"); got != 2 {
		t.Fatalf("parte 1 chamada %d vez(es); esperado 2 (rodada 0 + 1 tentativa da rodada 1)", got)
	}
	if got := callCount(t, state, "review-part-2.md"); got != 3 {
		t.Fatalf("parte 2 chamada %d vez(es); esperado 3 (rodada 0 + falha + sucesso)", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != 2 {
		t.Fatalf("parte 3 chamada %d vez(es); esperado 2 (rodada 0 + rodada 1)", got)
	}
	reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	found := false
	for _, event := range reused {
		if event["round"] == float64(1) && event["part"] == float64(1) {
			found = true
			files, _ := event["files"].([]any)
			if len(files) != 1 || files[0] != "a/one.txt" || event["hash"] == "" {
				t.Fatalf("evento reused inesperado: %+v", event)
			}
		}
	}
	if !found {
		t.Fatalf("parte 1 da rodada 1 não foi reaproveitada: %+v", reused)
	}
	if got := readReviewWorkFile(t, loaded, "review.md"); got != baselineReview {
		t.Fatalf("review.md divergente do baseline após retomada:\n%s\n---\n%s", got, baselineReview)
	}
}
