package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func reviewResumeFixture(t *testing.T, runID string, limit, maxRounds int, reviewTail, correctTail string) (*Pipeline, *config.Config, *RunState, string) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()

	reviewScript := "#!/bin/sh\n" +
		"dir='" + state + "'\n" +
		"mkdir -p \"$dir\" .aiw-run\n" +
		retryCounterScript(state, "review-count") +
		"printf '%s' \"$1\" > \"$dir/review-prompt-$n.txt\"\n" +
		reviewTail
	reviewer := writeRetryScript(t, state, "reviewer.sh", reviewScript)
	cfg.Defaults.ReviewMaxDiffBytes = &limit
	cfg.Defaults.MaxReviewRounds = maxRounds
	cfg.Engines["test-reviewer"] = config.EngineConfig{Driver: "exec", Command: []string{reviewer}}
	cfg.Stages = map[string]config.StageConfig{"review": {Engine: "test-reviewer"}}

	if correctTail != "" {
		correctScript := "#!/bin/sh\n" +
			"dir='" + state + "'\n" +
			"mkdir -p \"$dir\" .aiw-run\n" +
			retryCounterScript(state, "correct-count") +
			"printf '%s' \"$1\" > \"$dir/correct-prompt-$n.txt\"\n" +
			correctTail
		corrector := writeRetryScript(t, state, "corrector.sh", correctScript)
		cfg.Engines["test-corrector"] = config.EngineConfig{Driver: "exec", Command: []string{corrector}}
		cfg.Stages["correct"] = config.StageConfig{Engine: "test-corrector"}
	}

	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModeLocal)
	runTestGit(t, run.Worktree, "rm", "change-"+runID+".txt")
	runTestGit(t, run.Worktree, "commit", "-m", "revert seed change")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	return p, cfg, run, state
}

func runReviewLoopOnce(t *testing.T, p *Pipeline, run *RunState, st *StageState) error {
	t.Helper()
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review"})
	defer trace.End(nil, nil)
	return p.reviewLoop(context.Background(), run, trace, st, 0)
}

func callCount(t *testing.T, state, name string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "calls-"+name))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "call\n")
}

func resetCounter(t *testing.T, state, name string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, name))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &n); err != nil {
		t.Fatalf("contador %s inválido %q: %v", name, data, err)
	}
	return n
}

func reviewEventsNamed(t *testing.T, cfg *config.Config, runID, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, event := range readEvents(t, cfg, runID) {
		if event["name"] == name {
			out = append(out, event)
		}
	}
	return out
}

func writeThreePartWorktreeFiles(t *testing.T, run *RunState) {
	t.Helper()
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("x", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("y", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "c", "three.txt"), strings.Repeat("z", 200)+"\n")
}

func partReviewerTail(failPart string, roundOneApproves bool) string {
	failBlock := ""
	if failPart != "" {
		failBlock = "if [ \"$part\" = \"" + failPart + "\" ] && [ ! -f \"$dir/fail-used\" ]; then\n  touch \"$dir/fail-used\"\n  exit 1\nfi\n"
	}
	roundOneBlock := ""
	if roundOneApproves {
		roundOneBlock = "if printf '%s\\n' \"$1\" | grep -q 'correction-round-1.md'; then\n  printf 'APROVADO\\n' > \"$target\"\n  exit 0\nfi\n"
	}
	return `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
` + failBlock + roundOneBlock +
		`if [ "$part" = "review-part-1.md" ]; then printf 'BLOCKING: a/one.txt: bloqueio um\n' > "$target"; fi
if [ "$part" = "review-part-2.md" ]; then printf 'BLOCKING: b/two.txt: bloqueio dois\n' > "$target"; fi
if [ "$part" = "review-part-3.md" ]; then printf 'APROVADO\n' > "$target"; fi
`
}

func approvePartReviewerTail(failPart string) string {
	failBlock := ""
	if failPart != "" {
		failBlock = "if [ \"$part\" = \"" + failPart + "\" ] && [ ! -f \"$dir/fail-used\" ]; then\n  touch \"$dir/fail-used\"\n  exit 1\nfi\n"
	}
	return `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
` + failBlock + `printf 'APROVADO\n' > "$target"
`
}

const writeCorrectionTargetTail = `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste %s\n' "$(basename "$target")" > "$target"
`

func TestReviewResumeReusesCompletedPartsAndMatchesBaseline(t *testing.T) {
	t.Parallel()
	baseline, _, baselineRun, baselineState := reviewResumeFixture(t, "run-review-resume-baseline", 260, 2, partReviewerTail("", true), writeCorrectionTargetTail)
	writeThreePartWorktreeFiles(t, baselineRun)
	if err := runReviewLoopOnce(t, baseline, baselineRun, baselineRun.stage("review")); err != nil {
		t.Fatalf("baseline reviewLoop: %v", err)
	}
	baselineReview := readReviewWorkFile(t, baselineRun, "review.md")
	baselineRound0 := readReviewWorkFile(t, baselineRun, "review-round-0.md")
	baselineRound1 := readReviewWorkFile(t, baselineRun, "review-round-1.md")
	if resetCounter(t, baselineState, "review-count") != 4 || resetCounter(t, baselineState, "correct-count") != 1 {
		t.Fatalf("baseline chamadas review=%d correct=%d", resetCounter(t, baselineState, "review-count"), resetCounter(t, baselineState, "correct-count"))
	}
	blockers := parseBlocking(baselineRound0)
	if len(blockers) != 2 || blockers[0] != "BLOCKING: a/one.txt: bloqueio um" || blockers[1] != "BLOCKING: b/two.txt: bloqueio dois" {
		t.Fatalf("ordem dos blockers na rodada 0 = %v", blockers)
	}

	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-interrupt", 260, 2, partReviewerTail("review-part-3.md", true), writeCorrectionTargetTail)
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na parte 3")
	}
	if got := callCount(t, state, "review-part-1.md"); got != 1 {
		t.Fatalf("chamadas parte 1 antes da retomada = %d", got)
	}
	if got := callCount(t, state, "review-part-2.md"); got != 1 {
		t.Fatalf("chamadas parte 2 antes da retomada = %d", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != 1 {
		t.Fatalf("chamadas parte 3 (falha) = %d", got)
	}

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 0 || loaded.ReviewProgress.Step != ReviewStepReview ||
		loaded.ReviewProgress.Part != 3 || loaded.ReviewProgress.Total != 3 {
		t.Fatalf("progresso após interrupção = %+v", loaded.ReviewProgress)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada reviewLoop: %v", err)
	}

	if got := callCount(t, state, "review-part-1.md"); got != 1 {
		t.Fatalf("parte 1 deveria ter 1 chamada na rodada 0 (reaproveitada na retomada e ausente da diferença depois); obtive %d", got)
	}
	if got := callCount(t, state, "review-part-2.md"); got != 1 {
		t.Fatalf("parte 2 deveria ter 1 chamada na rodada 0 (reaproveitada na retomada e ausente da diferença depois); obtive %d", got)
	}
	if got := callCount(t, state, "review-part-3.md"); got != 2 {
		t.Fatalf("parte 3 deveria ter falha + rodada 0; obtive %d", got)
	}
	reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	if len(reused) != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2: %+v", len(reused), reused)
	}
	for i, event := range reused {
		wantPart := float64(i + 1)
		if event["round"] != float64(0) || event["part"] != wantPart || event["total"] != float64(3) {
			t.Fatalf("evento reused[%d] inesperado: %+v", i, event)
		}
		files, _ := event["files"].([]any)
		wantFile := []string{"a/one.txt", "b/two.txt"}[i]
		if len(files) != 1 || files[0] != wantFile || event["hash"] == "" {
			t.Fatalf("evento reused[%d] sem arquivos/hash esperados: %+v", i, event)
		}
	}
	if got := readReviewWorkFile(t, loaded, "review.md"); got != baselineReview {
		t.Fatalf("review.md divergente do baseline")
	}
	if got := readReviewWorkFile(t, loaded, "review-round-0.md"); got != baselineRound0 {
		t.Fatalf("review-round-0.md divergente do baseline")
	}
	if got := readReviewWorkFile(t, loaded, "review-round-1.md"); got != baselineRound1 {
		t.Fatalf("review-round-1.md divergente do baseline")
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func TestReviewResumeInvalidatesWhenDiffChanges(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-diff-changed", 260, 2, approvePartReviewerTail("review-part-3.md"), "")
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na parte 3")
	}

	// Mesmo tamanho, conteúdo diferente: o hash do trecho cru precisa mudar.
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("q", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("q", 200)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "c", "three.txt"), strings.Repeat("q", 200)+"\n")

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada reviewLoop: %v", err)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.part.reused"); len(events) != 0 {
		t.Fatalf("nenhuma parte deveria ser reaproveitada após mudar o diff: %+v", events)
	}
	for _, part := range []string{"review-part-1.md", "review-part-2.md", "review-part-3.md"} {
		if got := callCount(t, state, part); got != 2 {
			t.Fatalf("chamadas %s = %d; esperado 2 (antes/depois da mudança)", part, got)
		}
	}

	baseline, _, baselineRun, _ := reviewResumeFixture(t, "run-review-resume-diff-baseline", 260, 2, approvePartReviewerTail(""), "")
	writeTestFile(t, filepath.Join(baselineRun.Worktree, "a", "one.txt"), strings.Repeat("q", 200)+"\n")
	writeTestFile(t, filepath.Join(baselineRun.Worktree, "b", "two.txt"), strings.Repeat("q", 200)+"\n")
	writeTestFile(t, filepath.Join(baselineRun.Worktree, "c", "three.txt"), strings.Repeat("q", 200)+"\n")
	if err := runReviewLoopOnce(t, baseline, baselineRun, baselineRun.stage("review")); err != nil {
		t.Fatalf("baseline alterado: %v", err)
	}
	if got := readReviewWorkFile(t, loaded, "review.md"); got != readReviewWorkFile(t, baselineRun, "review.md") {
		t.Fatalf("review.md divergente do baseline do diff novo")
	}
}

func scenario3Files(t *testing.T, run *RunState) {
	t.Helper()
	writeTestFile(t, filepath.Join(run.Worktree, "a", "a.txt"), "a\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "b1.txt"), strings.Repeat("b", 150)+"\n")
	writeTestFile(t, filepath.Join(run.Worktree, "b", "b2.txt"), strings.Repeat("c", 150)+"\n")
}

func TestReviewResumeDifferentDivisionReusesOnlyMatchingParts(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-division", 260, 2, approvePartReviewerTail("review-part-2.md"), "")
	scenario3Files(t, run)
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int{}
	for _, file := range parseDiffFiles(diff) {
		sizes[file.Path] = file.Bytes
	}
	groupB := sizes["b/b1.txt"] + sizes["b/b2.txt"]
	if groupB <= 0 {
		t.Fatalf("tamanhos inesperados: %+v", sizes)
	}
	oldLimit := groupB - 1
	newLimit := groupB
	p.Cfg.Defaults.ReviewMaxDiffBytes = &oldLimit

	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na segunda parte")
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("chamadas antes da retomada = %d; esperado 2", got)
	}

	p.Cfg.Defaults.ReviewMaxDiffBytes = &newLimit
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada com divisão nova: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 3 {
		t.Fatalf("chamadas após retomada = %d; esperado 3 (só a parte nova)", got)
	}
	reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
	if len(reused) != 1 {
		t.Fatalf("review.part.reused = %d; esperado 1: %+v", len(reused), reused)
	}
	files, _ := reused[0]["files"].([]any)
	if reused[0]["round"] != float64(0) || reused[0]["part"] != float64(1) || reused[0]["total"] != float64(2) || len(files) != 1 || files[0] != "a/a.txt" {
		t.Fatalf("evento reused inesperado: %+v", reused[0])
	}
	review := readReviewWorkFile(t, loaded, "review.md")
	for _, want := range []string{"| b/b1.txt | 2 |", "| b/b2.txt | 2 |"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review.md sem cobertura %q:\n%s", want, review)
		}
	}

	baseline, _, baselineRun, _ := reviewResumeFixture(t, "run-review-resume-division-baseline", newLimit, 2, approvePartReviewerTail(""), "")
	scenario3Files(t, baselineRun)
	if err := runReviewLoopOnce(t, baseline, baselineRun, baselineRun.stage("review")); err != nil {
		t.Fatalf("baseline divisão nova: %v", err)
	}
	if got := readReviewWorkFile(t, loaded, "review.md"); got != readReviewWorkFile(t, baselineRun, "review.md") {
		t.Fatalf("review.md divergente do baseline com divisão nova")
	}
	if got := readReviewWorkFile(t, loaded, "review-round-0.md"); got != readReviewWorkFile(t, baselineRun, "review-round-0.md") {
		t.Fatalf("review-round-0.md divergente do baseline com divisão nova")
	}
}

func TestReviewResumeRoundTwoHonorsMaxReviewRounds(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-review.md"
if printf '%s\n' "$1" | grep -q 'correction-round-2.md'; then
  if [ ! -f "$dir/fail-used" ]; then
    touch "$dir/fail-used"
    exit 1
  fi
  printf 'BLOCKING: file.txt: ainda bloqueado r2\n' > "$target"
  exit 0
fi
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'BLOCKING: file.txt: bloqueio r1\n' > "$target"
  exit 0
fi
printf 'BLOCKING: file.txt: bloqueio r0\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-round2", 10000, 2, reviewTail, writeCorrectionTargetTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")

	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na revisão da rodada 2")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 2 || loaded.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso após falha na rodada 2 = %+v", loaded.ReviewProgress)
	}
	if got := loaded.stage("review").Rounds; got != 2 {
		t.Fatalf("st.Rounds após falha = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("correções antes da retomada = %d; esperado 2", got)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.blocking"); len(events) != 2 {
		t.Fatalf("review.blocking antes da retomada = %d; esperado 2", len(events))
	}

	st := loaded.stage("review")
	st.Rounds = 0
	err = runReviewLoopOnce(t, p, loaded, st)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("retomada deveria pausar, err = %v", err)
	}
	if st.Rounds != 2 {
		t.Fatalf("st.Rounds restaurado = %d; esperado 2", st.Rounds)
	}
	if got := readReviewWorkFile(t, loaded, "review-blockers.md"); !strings.Contains(got, "ainda bloqueado r2") {
		t.Fatalf("review-blockers.md sem blocker da rodada 2:\n%s", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("não deveria iniciar correção da rodada 3: correct-count=%d", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 4 {
		t.Fatalf("chamadas de review = %d; esperado 4 (3 + só a rodada 2)", got)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "correction-round-3.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("correction-round-3.md não deveria existir: %v", err)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.blocking"); len(events) != 2 {
		t.Fatalf("review.blocking após retomada = %d; esperado 2: %+v", len(events), events)
	}
}

func TestReviewResumeInterruptedCorrectionSameRound(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-review.md"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
printf 'BLOCKING: file.txt: bloqueio r0\n' > "$target"
`
	correctTail := `if [ "$n" -eq 1 ]; then
  exit 1
fi
target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: corrigido %s\n' "$(basename "$target")" > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-correct", 10000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	testScript := writeRetryScript(t, state, "test-pass.sh", "#!/bin/sh\ndir='"+state+"'\n"+retryCounterScript(state, "test-count")+"exit 0\n")
	cfg.Codebase.TestCommands = []string{testScript}

	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na correção da rodada 1")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepCorrect {
		t.Fatalf("progresso após falha na correção = %+v", loaded.ReviewProgress)
	}
	if len(loaded.ReviewProgress.Blockers) != 1 || !strings.Contains(loaded.ReviewProgress.Blockers[0], "bloqueio r0") {
		t.Fatalf("blockers persistidos = %v", loaded.ReviewProgress.Blockers)
	}
	if got := loaded.stage("review").Rounds; got != 1 {
		t.Fatalf("st.Rounds após falha = %d; esperado 1", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count antes da retomada = %d; esperado 1", got)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.blocking"); len(events) != 1 {
		t.Fatalf("review.blocking antes da retomada = %d; esperado 1", len(events))
	}

	st := loaded.stage("review")
	if err := runReviewLoopOnce(t, p, loaded, st); err != nil {
		t.Fatalf("retomada da correção: %v", err)
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("correções = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "test-count"); got != 1 {
		t.Fatalf("testes = %d; esperado 1", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("reviews = %d; esperado 2 (rodada 0 e rodada 1)", got)
	}
	if st.Rounds != 1 {
		t.Fatalf("st.Rounds após retomada = %d; esperado 1", st.Rounds)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.blocking"); len(events) != 1 {
		t.Fatalf("retomada não deveria reemitir review.blocking: %d", len(events))
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "correction-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("correction-round-2.md não deveria existir: %v", err)
	}
	correctPrompt2 := readReviewStateFile(t, state, "correct-prompt-2.txt")
	if !strings.Contains(correctPrompt2, "bloqueio r0") || !strings.Contains(correctPrompt2, "correction-round-1.md") {
		t.Fatalf("prompt da retomada sem blocker/rodada 1:\n%s", correctPrompt2)
	}
	reviewPrompt2 := readReviewStateFile(t, state, "review-prompt-2.txt")
	if !strings.Contains(reviewPrompt2, "correction-round-1.md") {
		t.Fatalf("prompt da revisão da rodada 1 sem correction-round-1.md:\n%s", reviewPrompt2)
	}
	if got := readReviewWorkFile(t, loaded, "review-round-1.md"); !strings.HasPrefix(got, "APROVADO") {
		t.Fatalf("review-round-1.md inesperado:\n%s", got)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func TestReviewResumeInterruptedTestsSameRound(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'call\n' >> "$dir/calls-review.md"
if printf '%s\n' "$1" | grep -q 'correction-round-1.md'; then
  printf 'APROVADO\n' > "$target"
  exit 0
fi
printf 'BLOCKING: file.txt: bloqueio r0\n' > "$target"
`
	correctTail := `if [ "$n" -eq 2 ]; then
  exit 1
fi
target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: corrigido %s\n' "$(basename "$target")" > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-tests", 10000, 2, reviewTail, correctTail)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	cfg.Defaults.MaxTestRetries = 1
	testScript := writeRetryScript(t, state, "test-once.sh", `#!/bin/sh
dir='`+state+`'
`+retryCounterScript(state, "test-count")+`if [ "$n" -eq 1 ]; then
  printf 'TEST_FAIL_ONCE\n'
  exit 1
fi
printf 'TEST_PASS\n'
exit 0
`)
	cfg.Codebase.TestCommands = []string{testScript}

	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na retentativa de testes")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepTests {
		t.Fatalf("progresso após falha nos testes = %+v", loaded.ReviewProgress)
	}
	if got := loaded.stage("review").Rounds; got != 1 {
		t.Fatalf("st.Rounds após falha nos testes = %d; esperado 1", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("correções antes da retomada = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "test-count"); got != 1 {
		t.Fatalf("testes antes da retomada = %d; esperado 1", got)
	}

	st := loaded.stage("review")
	if err := runReviewLoopOnce(t, p, loaded, st); err != nil {
		t.Fatalf("retomada dos testes: %v", err)
	}
	if got := resetCounter(t, state, "test-count"); got != 2 {
		t.Fatalf("testes = %d; esperado 2", got)
	}
	if got := resetCounter(t, state, "correct-count"); got != 2 {
		t.Fatalf("correções na retomada não deveriam mudar: %d", got)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("reviews = %d; esperado 2 (rodada 0 e rodada 1)", got)
	}
	if st.Rounds != 1 {
		t.Fatalf("st.Rounds após retomada = %d; esperado 1", st.Rounds)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.blocking"); len(events) != 1 {
		t.Fatalf("retomada não deveria reemitir review.blocking: %d", len(events))
	}
	if got := readReviewWorkFile(t, loaded, "review-round-1.md"); !strings.HasPrefix(got, "APROVADO") {
		t.Fatalf("review-round-1.md inesperado:\n%s", got)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func TestResumeGatedReviewStageRunsReviewLoop(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'APROVADO\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-gated", 10000, 2, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	run.Status = "paused"
	run.stage("review").Status = "gated"
	run.stage("deliver").Status = "done"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.resume"})
	defer trace.End(nil, nil)
	if err := p.execute(context.Background(), run, trace, Options{}, 0); err != nil {
		t.Fatalf("execute: %v", err)
	}
	reviewStage := run.stage("review")
	if reviewStage.Status != "done" || reviewStage.Rounds != 1 {
		t.Fatalf("estágio review = %+v", reviewStage)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count = %d; esperado 1", got)
	}
	prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
	if !strings.Contains(prompt, "correction-round-1.md") {
		t.Fatalf("retomada não continuou na rodada 1:\n%s", prompt)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review-round-0.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("review-round-0.md não deveria existir: %v", err)
	}
	if got := readReviewWorkFile(t, run, "review-round-1.md"); !strings.HasPrefix(got, "APROVADO") {
		t.Fatalf("review-round-1.md inesperado:\n%s", got)
	}
}

func TestReviewResumeAfterRefineResetStartsAtRoundZero(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := reviewResumeFixture(t, "run-review-resume-refine", 260, 2, approvePartReviewerTail("review-part-3.md"), "")
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na parte 3")
	}
	if _, err := os.Stat(reviewCheckpointsPath(run)); err != nil {
		t.Fatalf("checkpoint deveria existir antes do reset: %v", err)
	}

	// Simula o que PrepareRefine faz no pipeline: limpa progresso e checkpoints.
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.ReviewProgress = nil
	loaded.stage("review").Rounds = 0
	if err := SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		reviewCheckpointsPath(loaded),
		filepath.Join(cfg.RunsDir(), run.ID, ReviewCheckpointsFile),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}

	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("reviewLoop após reset: %v", err)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.part.reused"); len(events) != 0 {
		t.Fatalf("refine não pode reaproveitar partes: %+v", events)
	}
	for _, part := range []string{"review-part-1.md", "review-part-2.md", "review-part-3.md"} {
		if got := callCount(t, state, part); got != 2 {
			t.Fatalf("chamadas %s = %d; esperado 2 (refeita após reset)", part, got)
		}
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 0 || loaded.ReviewProgress.Step != ReviewStepReview {
		t.Fatalf("progresso após reset = %+v", loaded.ReviewProgress)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "review-round-0.md")); err != nil {
		t.Fatalf("review-round-0.md ausente: %v", err)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "review-round-1.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("review-round-1.md não deveria existir: %v", err)
	}
}
