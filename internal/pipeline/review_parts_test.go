package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newReviewFixture(t *testing.T, runID string, maxBytes *int, scriptTail string) (*Pipeline, *RunState, string) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()
	script := "#!/bin/sh\n" +
		"dir='" + state + "'\n" +
		"mkdir -p \"$dir\" .aiw-run\n" +
		retryCounterScript(state, "review-count") +
		"printf '%s' \"$1\" > \"$dir/review-prompt-$n.txt\"\n" +
		scriptTail
	reviewer := writeRetryScript(t, state, "reviewer.sh", script)
	cfg.Defaults.ReviewMaxDiffBytes = maxBytes
	cfg.Engines["test-reviewer"] = config.EngineConfig{Driver: "exec", Command: []string{reviewer}}
	cfg.Stages = map[string]config.StageConfig{"review": {Engine: "test-reviewer"}}
	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModeLocal)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	return p, run, state
}

func callRunReview(t *testing.T, p *Pipeline, run *RunState, testLog string, round int) (string, error) {
	t.Helper()
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review"})
	defer trace.End(nil, nil)
	return p.runReview(context.Background(), run, trace, testLog, round, 0)
}

func writeReviewWorkFile(t *testing.T, run *RunState, name, content string) {
	t.Helper()
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", name), content)
}

func readReviewWorkFile(t *testing.T, run *RunState, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", name))
	if err != nil {
		t.Fatalf("lendo %s: %v", name, err)
	}
	return string(data)
}

func readReviewStateFile(t *testing.T, state, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, name))
	if err != nil {
		t.Fatalf("lendo %s: %v", name, err)
	}
	return string(data)
}

func reviewDiffSection(path, marker string) string {
	return "diff --git a/" + path + " b/" + path + "\n" +
		"--- a/" + path + "\n" +
		"+++ b/" + path + "\n" +
		"@@ -1 +1 @@\n" +
		"-old " + marker + "\n" +
		"+" + strings.Repeat(marker, 60) + "\n"
}

func partReviewDiff() string {
	return reviewDiffSection("a/one.txt", "x") +
		"diff --git a/b/bin.dat b/b/bin.dat\n" +
		"new file mode 100644\n" +
		"index 0000000..1111111\n" +
		"Binary files /dev/null and b/b/bin.dat differ\n" +
		reviewDiffSection("a/two.txt", "y")
}

func TestRunReviewByPartsPromptsArtifactsAndCoverage(t *testing.T) {
	t.Parallel()
	tail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if [ -f .aiw-run/review.md ]; then cp .aiw-run/review.md "$dir/review-md-during-$n.txt"; fi
if [ "$n" -eq 1 ]; then printf 'BLOCKING: a/one.txt: corrigir um\n' > "$target"; fi
if [ "$n" -eq 2 ]; then printf 'BLOCKING: a/two.txt: corrigir dois\n' > "$target"; fi
if [ "$n" -eq 3 ]; then printf 'APROVADO\n' > "$target"; fi
`
	limit := 260
	p, run, state := newReviewFixture(t, "run-review-parts", &limit, tail)
	diff := partReviewDiff()
	if len(diff) <= limit {
		t.Fatalf("diff de teste tem %d bytes, precisa exceder limite %d", len(diff), limit)
	}
	writeReviewWorkFile(t, run, "diff.patch", diff)
	writeReviewWorkFile(t, run, "review.md", "SENTINELA-REVIEW")
	writeReviewWorkFile(t, run, "review-part-1.md", "APROVADO antigo\n")

	final, err := callRunReview(t, p, run, "log pequeno", 0)
	if err != nil {
		t.Fatalf("runReview: %v", err)
	}
	if got := retryCounter(state, "review-count"); got != 3 {
		t.Fatalf("chamadas ao engine = %d, quer 3", got)
	}

	diffPath := p.workArtifact(run, "diff.patch")
	partFiles := [][]string{
		{"a/one.txt"},
		{"a/two.txt"},
		{"b/bin.dat"},
	}
	for i := 1; i <= 3; i++ {
		prompt := readReviewStateFile(t, state, fmt.Sprintf("review-prompt-%d.txt", i))
		for _, want := range []string{
			"Diff inline omitido: o diff completo tem " + fmt.Sprint(len(diff)) + " bytes e excede o limite de 260 bytes.",
			"Leia o diff completo em " + diffPath,
			"Índice completo de arquivos do diff:",
			"| a/one.txt | 1 | 1 | não |",
			"| a/two.txt | 1 | 1 | não |",
			"| b/bin.dat | 0 | 0 | sim |",
			fmt.Sprintf("Esta é a revisão da parte %d de 3.", i),
			"Grave a revisão em: " + p.workArtifact(run, fmt.Sprintf("review-part-%d.md", i)),
			"Foque a revisão nos arquivos desta parte, lendo " + diffPath,
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt %d sem %q:\n%s", i, want, prompt)
			}
		}
		for _, file := range partFiles[i-1] {
			if !strings.Contains(prompt, "- "+file+"\n") {
				t.Fatalf("prompt %d sem arquivo da parte %q:\n%s", i, file, prompt)
			}
		}
		for _, notWant := range []string{
			"diff --git",
			"...(truncado)",
			"Grave a revisão em: " + p.workArtifact(run, "review.md"),
		} {
			if strings.Contains(prompt, notWant) {
				t.Fatalf("prompt %d não deveria conter %q:\n%s", i, notWant, prompt)
			}
		}
		snapshot := readReviewStateFile(t, state, fmt.Sprintf("review-md-during-%d.txt", i))
		if snapshot != "SENTINELA-REVIEW" {
			t.Fatalf("review.md foi alterado durante a parte %d: %q", i, snapshot)
		}
		partContent := readReviewWorkFile(t, run, fmt.Sprintf("review-part-%d.md", i))
		if strings.TrimSpace(partContent) == "" {
			t.Fatalf("review-part-%d.md vazio", i)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", fmt.Sprintf("review-part-%d.output.md", i))); err != nil {
			t.Fatalf("review-part-%d.output.md ausente: %v", i, err)
		}
	}
	if got := readReviewWorkFile(t, run, "review-part-1.md"); !strings.Contains(got, "BLOCKING: a/one.txt: corrigir um") {
		t.Fatalf("review-part-1.md inesperado: %q", got)
	}
	if got := readReviewWorkFile(t, run, "review-part-3.md"); strings.TrimSpace(got) != "APROVADO" {
		t.Fatalf("review-part-3.md inesperado: %q", got)
	}

	review := readReviewWorkFile(t, run, "review.md")
	round := readReviewWorkFile(t, run, "review-round-0.md")
	if review != final || round != final {
		t.Fatalf("artefatos finais divergem\nexpected=%q\nreview=%q\nround=%q", final, review, round)
	}
	if strings.Contains(review, "APROVADO") {
		t.Fatalf("revisão final com blockers não pode conter APROVADO:\n%s", review)
	}
	blockers := parseBlocking(review)
	if len(blockers) != 2 || blockers[0] != "BLOCKING: a/one.txt: corrigir um" || blockers[1] != "BLOCKING: a/two.txt: corrigir dois" {
		t.Fatalf("blockers = %v", blockers)
	}
	if strings.Index(review, "BLOCKING: a/one.txt") > strings.Index(review, "BLOCKING: a/two.txt") {
		t.Fatalf("blockers fora da ordem das partes:\n%s", review)
	}
	for _, want := range []string{
		"## Cobertura",
		"| Arquivo | Parte |",
		"| a/one.txt | 1 |",
		"| a/two.txt | 2 |",
		"| b/bin.dat | 3 |",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("revisão final sem %q:\n%s", want, review)
		}
	}
}

func TestRunReviewByPartsApproved(t *testing.T) {
	t.Parallel()
	tail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'APROVADO\n' > "$target"
`
	limit := 260
	p, run, state := newReviewFixture(t, "run-review-parts-approved", &limit, tail)
	diff := partReviewDiff()
	writeReviewWorkFile(t, run, "diff.patch", diff)

	final, err := callRunReview(t, p, run, "", 0)
	if err != nil {
		t.Fatalf("runReview: %v", err)
	}
	if got := retryCounter(state, "review-count"); got != 3 {
		t.Fatalf("chamadas ao engine = %d, quer 3", got)
	}
	if !strings.HasPrefix(final, "APROVADO\n") {
		t.Fatalf("revisão aprovada deveria começar com APROVADO:\n%s", final)
	}
	if blockers := parseBlocking(final); len(blockers) != 0 {
		t.Fatalf("blockers = %v", blockers)
	}
	for _, want := range []string{"| a/one.txt | 1 |", "| a/two.txt | 2 |", "| b/bin.dat | 3 |"} {
		if !strings.Contains(final, want) {
			t.Fatalf("revisão final sem %q:\n%s", want, final)
		}
	}
	if got := readReviewWorkFile(t, run, "review-round-0.md"); got != final {
		t.Fatalf("review-round-0.md divergente: %q", got)
	}
}

func TestRunReviewSinglePassInlineDiff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		content    string
		wantPrefix string
	}{
		{name: "aprovado", content: "APROVADO\n", wantPrefix: "APROVADO\n"},
		{name: "blocking", content: "BLOCKING: README.md: ajustar\n", wantPrefix: "BLOCKING: README.md: ajustar\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tail := "target=$(printf '%s\\n' \"$1\" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)\n" +
				"printf '" + strings.TrimSuffix(tc.content, "\n") + "\\n' > \"$target\"\n"
			p, run, state := newReviewFixture(t, "run-review-single-"+tc.name, nil, tail)
			diff := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-antigo\n+novo\n"
			writeReviewWorkFile(t, run, "diff.patch", diff)

			final, err := callRunReview(t, p, run, "log inline", 0)
			if err != nil {
				t.Fatalf("runReview: %v", err)
			}
			if got := retryCounter(state, "review-count"); got != 1 {
				t.Fatalf("chamadas ao engine = %d, quer 1", got)
			}
			prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
			for _, want := range []string{
				"+novo",
				"Diff atual:",
				"Grave a revisão em: " + p.workArtifact(run, "review.md"),
				"Log de testes:\nlog inline",
			} {
				if !strings.Contains(prompt, want) {
					t.Fatalf("prompt sem %q:\n%s", want, prompt)
				}
			}
			for _, notWant := range []string{"Diff inline omitido", "Índice completo de arquivos do diff:", "...(truncado)"} {
				if strings.Contains(prompt, notWant) {
					t.Fatalf("prompt não deveria conter %q:\n%s", notWant, prompt)
				}
			}
			if !strings.HasPrefix(final, tc.wantPrefix) {
				t.Fatalf("revisão final não preserva saída do engine:\n%s", final)
			}
			if tc.name == "aprovado" {
				if blockers := parseBlocking(final); len(blockers) != 0 {
					t.Fatalf("blockers = %v", blockers)
				}
			} else if blockers := parseBlocking(final); len(blockers) != 1 || blockers[0] != "BLOCKING: README.md: ajustar" {
				t.Fatalf("blockers = %v", blockers)
			}
			for _, want := range []string{"## Cobertura", "| README.md | 1 |"} {
				if !strings.Contains(final, want) {
					t.Fatalf("revisão final sem %q:\n%s", want, final)
				}
			}
			if got := readReviewWorkFile(t, run, "review.md"); got != final {
				t.Fatalf("review.md divergente: %q", got)
			}
			if got := readReviewWorkFile(t, run, "review-round-0.md"); got != final {
				t.Fatalf("review-round-0.md divergente: %q", got)
			}
		})
	}
}

func TestRunReviewEmptyDiffAccepted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		diff string
	}{
		{name: "vazio", diff: ""},
		{name: "sem-secoes", diff: "conteudo sem cabecalho de diff\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tail := "target=$(printf '%s\\n' \"$1\" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)\nprintf 'APROVADO\\n' > \"$target\"\n"
			p, run, state := newReviewFixture(t, "run-review-empty-"+tc.name, nil, tail)
			writeReviewWorkFile(t, run, "diff.patch", tc.diff)

			final, err := callRunReview(t, p, run, "", 0)
			if err != nil {
				t.Fatalf("runReview: %v", err)
			}
			if got := retryCounter(state, "review-count"); got != 1 {
				t.Fatalf("chamadas ao engine = %d, quer 1", got)
			}
			if !strings.HasPrefix(final, "APROVADO\n") {
				t.Fatalf("revisão final inesperada:\n%s", final)
			}
			wantCoverage := "## Cobertura\n\n| Arquivo | Parte |\n|---|---|\n"
			if !strings.HasSuffix(final, wantCoverage) {
				t.Fatalf("revisão final sem tabela vazia terminando em cabeçalho:\n%s", final)
			}
		})
	}
}

func TestRunReviewAboveLimitWithoutSectionsFails(t *testing.T) {
	t.Parallel()
	limit := 10
	p, run, _ := newReviewFixture(t, "run-review-no-sections", &limit, ":")
	writeReviewWorkFile(t, run, "diff.patch", "conteudo acima do limite sem secoes\n")
	if _, err := callRunReview(t, p, run, "", 0); err == nil || !strings.Contains(err.Error(), "sem seções") {
		t.Fatalf("err = %v; esperado erro de diff sem seções", err)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review.md")); !os.IsNotExist(err) {
		t.Fatalf("review.md não deveria ser gravado: %v", err)
	}
}

func TestRunReviewTestLogTruncation(t *testing.T) {
	t.Parallel()
	tail := "target=$(printf '%s\\n' \"$1\" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)\nprintf 'APROVADO\\n' > \"$target\"\n"
	diff := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-a\n+b\n"

	t.Run("truncado", func(t *testing.T) {
		p, run, state := newReviewFixture(t, "run-review-log-truncated", nil, tail)
		writeReviewWorkFile(t, run, "diff.patch", diff)
		log := strings.Repeat("L", 40000)
		if _, err := callRunReview(t, p, run, log, 0); err != nil {
			t.Fatalf("runReview: %v", err)
		}
		prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
		for _, want := range []string{
			"Log de testes (extrato: estratégia head_tail",
			"de 40000 bytes",
			"linhas citadas [L<n>] referem-se ao log completo em " + p.workArtifact(run, "test.log"),
			"[L1] ",
			"bytes omitidos",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt sem %q:\n%s", want, prompt)
			}
		}
		if strings.Contains(prompt, "...(truncado)") {
			t.Fatalf("prompt não deveria conter ...(truncado):\n%s", prompt)
		}
		if strings.Contains(prompt, strings.Repeat("L", 30001)) {
			t.Fatal("prompt contém mais de 30000 bytes do log")
		}
	})

	t.Run("pequeno", func(t *testing.T) {
		p, run, state := newReviewFixture(t, "run-review-log-small", nil, tail)
		writeReviewWorkFile(t, run, "diff.patch", diff)
		if _, err := callRunReview(t, p, run, "log pequeno\n", 0); err != nil {
			t.Fatalf("runReview: %v", err)
		}
		prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
		if !strings.Contains(prompt, "Log de testes:\nlog pequeno\n") {
			t.Fatalf("prompt sem log inline:\n%s", prompt)
		}
		if strings.Contains(prompt, "Log de testes truncado") {
			t.Fatalf("prompt não deveria avisar truncamento:\n%s", prompt)
		}
	})

	if got := truncateForPrompt("abcdef", 3); got != "abc\n...(truncado)\n" {
		t.Fatalf("truncateForPrompt = %q", got)
	}
	if got := truncateForPrompt("abc", 3); got != "abc" {
		t.Fatalf("truncateForPrompt curto = %q", got)
	}
}

func TestRunReviewPartFallbackAndErrors(t *testing.T) {
	t.Parallel()
	diff := reviewDiffSection("a/one.txt", "x")
	limit := 100
	if len(diff) <= limit {
		t.Fatalf("diff de teste tem %d bytes, quer > %d", len(diff), limit)
	}

	t.Run("fallback sobre artefato obsoleto", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-review-part-fallback", &limit, "printf 'BLOCKING: a/one.txt: fallback\\n'\n")
		writeReviewWorkFile(t, run, "diff.patch", diff)
		writeReviewWorkFile(t, run, "review-part-1.md", "APROVADO antigo\n")
		final, err := callRunReview(t, p, run, "", 0)
		if err != nil {
			t.Fatalf("runReview: %v", err)
		}
		if strings.Contains(final, "APROVADO") || !strings.HasPrefix(final, "BLOCKING: a/one.txt: fallback\n") {
			t.Fatalf("fallback não usado corretamente:\n%s", final)
		}
		if got := readReviewWorkFile(t, run, "review-part-1.md"); !strings.Contains(got, "BLOCKING: a/one.txt: fallback") {
			t.Fatalf("review-part-1.md sem fallback: %q", got)
		}
	})

	t.Run("erro sobre artefato obsoleto", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-review-part-error", &limit, ":")
		writeReviewWorkFile(t, run, "diff.patch", diff)
		writeReviewWorkFile(t, run, "review-part-1.md", "APROVADO antigo\n")
		if _, err := callRunReview(t, p, run, "", 0); err == nil || !strings.Contains(err.Error(), "review-part-1.md") {
			t.Fatalf("err = %v; esperado erro mencionando review-part-1.md", err)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review-part-1.md")); !os.IsNotExist(err) {
			t.Fatalf("artefato obsoleto deveria ter sido removido: %v", err)
		}
	})
}

func TestRunReviewSinglePassFallbackAndErrors(t *testing.T) {
	t.Parallel()
	diff := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-a\n+b\n"

	t.Run("fallback sobre review.md obsoleto", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-review-single-fallback", nil, "printf 'BLOCKING: README.md: fallback\\n'\n")
		writeReviewWorkFile(t, run, "diff.patch", diff)
		writeReviewWorkFile(t, run, "review.md", "APROVADO antigo\n")
		final, err := callRunReview(t, p, run, "", 0)
		if err != nil {
			t.Fatalf("runReview: %v", err)
		}
		if strings.Contains(final, "APROVADO") || !strings.HasPrefix(final, "BLOCKING: README.md: fallback\n") {
			t.Fatalf("fallback não usado sobre resíduo:\n%s", final)
		}
	})

	t.Run("erro sobre review.md obsoleto", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-review-single-error", nil, ":")
		writeReviewWorkFile(t, run, "diff.patch", diff)
		writeReviewWorkFile(t, run, "review.md", "APROVADO antigo\n")
		if _, err := callRunReview(t, p, run, "", 0); err == nil || !strings.Contains(err.Error(), "review.md") {
			t.Fatalf("err = %v; esperado erro mencionando review.md", err)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review.md")); !os.IsNotExist(err) {
			t.Fatalf("review.md obsoleto deveria ter sido removido: %v", err)
		}
	})
}

func TestRunReviewRoundRecomputesDiff(t *testing.T) {
	t.Parallel()
	tail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if [ "$n" -eq 1 ]; then printf 'BLOCKING: a/one.txt: rodada 0\n' > "$target"; else printf 'APROVADO\n' > "$target"; fi
`
	limit := 100
	p, run, state := newReviewFixture(t, "run-review-rounds", &limit, tail)
	writeTestFile(t, filepath.Join(run.Worktree, "a", "one.txt"), strings.Repeat("x", 60)+"\n")
	writeReviewWorkFile(t, run, "diff.patch", reviewDiffSection("a/one.txt", "x"))

	round0, err := callRunReview(t, p, run, "", 0)
	if err != nil {
		t.Fatalf("runReview round 0: %v", err)
	}
	if !strings.HasPrefix(round0, "BLOCKING: a/one.txt: rodada 0\n") || !strings.Contains(round0, "| a/one.txt | 1 |") {
		t.Fatalf("round 0 inesperado:\n%s", round0)
	}

	writeTestFile(t, filepath.Join(run.Worktree, "b", "two.txt"), strings.Repeat("y", 60)+"\n")
	writeReviewWorkFile(t, run, "diff.patch", reviewDiffSection("a/one.txt", "x")+reviewDiffSection("b/two.txt", "y"))
	round1, err := callRunReview(t, p, run, "", 1)
	if err != nil {
		t.Fatalf("runReview round 1: %v", err)
	}
	if got := retryCounter(state, "review-count"); got != 3 {
		t.Fatalf("chamadas ao engine = %d, quer 3 (parte rodada 0 + parte diferença + verificação? não)", got)
	}
	if !strings.HasPrefix(round1, "APROVADO\n") || !strings.Contains(round1, "| b/two.txt | 1 |") {
		t.Fatalf("round 1 inesperado:\n%s", round1)
	}
	if strings.Contains(round1, "| a/one.txt | 1 |") || !strings.Contains(round1, "| a/one.txt | anterior |") {
		t.Fatalf("round 1 deveria marcar a/one.txt como revisado anteriormente:\n%s", round1)
	}
	if got := readReviewWorkFile(t, run, "review-part-1.md"); !strings.HasPrefix(got, "APROVADO") {
		t.Fatalf("review-part-1.md deveria refletir rodada atual: %q", got)
	}
	preserved := readReviewWorkFile(t, run, "review-round-0.md")
	if preserved != round0 || !strings.Contains(preserved, "| a/one.txt | 1 |") {
		t.Fatalf("review-round-0.md não preservado:\n%s", preserved)
	}
	if got := readReviewWorkFile(t, run, "review-round-1.md"); got != round1 {
		t.Fatalf("review-round-1.md divergente: %q", got)
	}
}
