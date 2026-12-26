package pipeline

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const groupedRepeatedBlocker = "BLOCKING: a/one.txt:1: [partes 1, 3] 2 descrições, responda a todas: (1) a/one.txt:1: primeiro problema (2) a/one.txt:1: segundo problema"

// Prefixos de texto sem local reconhecível, conforme a spec.
var unlocatedBlockerPrefixes = []string{
	"`a.go:10`: ",
	"**a.go:10**: ",
	"[a.go:10]: ",
	"[CRITICAL] a.go:10: ",
	"a/one.txt: ",
	"a.go:20-10: ",
	"meu dir/a.go:10: ",
}

func partItems(part int, texts ...string) reviewPartBlockers {
	items := make([]string, 0, len(texts))
	for _, text := range texts {
		items = append(items, "BLOCKING: "+text)
	}
	return reviewPartBlockers{Part: part, Items: items}
}

func assertGroupedBlockers(t *testing.T, parts []reviewPartBlockers, want ...string) {
	t.Helper()
	if got := groupReviewBlockers(parts); !slices.Equal(got, want) {
		t.Fatalf("grupos divergentes\nobtido:\n%s\nesperado:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseReviewBlockerLocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text       string
		path       string
		start, end int
	}{
		{"a.go:10: x", "a.go", 10, 10},
		{"a.go:8-12: x", "a.go", 8, 12},
		{"app/[id]/page.tsx:10: x", "app/[id]/page.tsx", 10, 10},
		{"app/(site)/page.tsx:10: x", "app/(site)/page.tsx", 10, 10},
		{"a.go:10", "a.go", 10, 10},
		{"a.go:8-12", "a.go", 8, 12},
		{"a.go:10:5: x", "a.go", 10, 10},
		{"a.go:10, b.go:20: x", "a.go", 10, 10},
		{"a.go:10 — x", "a.go", 10, 10},
	} {
		want := reviewBlockerLocation{Path: tc.path, Start: tc.start, End: tc.end}
		if got, ok := parseReviewBlockerLocation(tc.text); !ok || got != want {
			t.Errorf("%q = %+v, %v; esperado %+v", tc.text, got, ok, want)
		}
	}

	unlocated := []string{
		"", "a.go:10a: x", "a.go:10é: x", "a.go:10_: x", "a.go:10-: x", "a.go:10-12-14: x", "a.go:10-12a: x",
		"a.go:0: x", ":10: x", "\"a.go:10\": x", "'a.go:10': x", "<a.go:10>: x", "(a.go:10): x",
		"a.go:99999999999999999999: x", "a.go:1-99999999999999999999: x",
	}
	for _, prefix := range unlocatedBlockerPrefixes {
		unlocated = append(unlocated, prefix+"x")
	}
	for _, text := range unlocated {
		if got, ok := parseReviewBlockerLocation(text); ok {
			t.Errorf("%q deveria ser item sem local; obtive %+v", text, got)
		}
	}
}

func TestGroupReviewBlockersSameLocation(t *testing.T) {
	t.Parallel()
	const wide = "docs/guia.md:121-132: exemplo desatualizado"
	const narrow = "docs/guia.md:121-126: falta citar o limite"
	for _, tc := range []struct {
		name  string
		parts []reviewPartBlockers
		want  string
	}{
		{
			"mesma linha",
			[]reviewPartBlockers{partItems(1, "a.go:10: x"), partItems(2, "a.go:10: y")},
			"BLOCKING: a.go:10: [partes 1, 2] 2 descrições, responda a todas: (1) a.go:10: x (2) a.go:10: y",
		},
		{
			"faixa larga primeiro",
			[]reviewPartBlockers{partItems(1, wide), partItems(3, narrow)},
			"BLOCKING: docs/guia.md:121-132: [partes 1, 3] 2 descrições, responda a todas: (1) " + wide + " (2) " + narrow,
		},
		{
			"faixa estreita primeiro",
			[]reviewPartBlockers{partItems(1, narrow), partItems(3, wide)},
			"BLOCKING: docs/guia.md:121-132: [partes 1, 3] 2 descrições, responda a todas: (1) " + narrow + " (2) " + wide,
		},
		{
			"linha dentro da faixa",
			[]reviewPartBlockers{partItems(1, "a.go:10: x"), partItems(2, "a.go:8-12: y")},
			"BLOCKING: a.go:8-12: [partes 1, 2] 2 descrições, responda a todas: (1) a.go:10: x (2) a.go:8-12: y",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertGroupedBlockers(t, tc.parts, tc.want)
		})
	}
}

func TestGroupReviewBlockersOverlapChain(t *testing.T) {
	t.Parallel()
	texts := []string{"a.go:1-5: x", "a.go:9-12: y", "a.go:4-10: z"}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		first, second, third := texts[order[0]], texts[order[1]], texts[order[2]]
		assertGroupedBlockers(t,
			[]reviewPartBlockers{partItems(1, first), partItems(2, second), partItems(3, third)},
			"BLOCKING: a.go:1-12: [partes 1, 2, 3] 3 descrições, responda a todas: (1) "+first+" (2) "+second+" (3) "+third)
	}
}

func TestGroupReviewBlockersKeepsSeparate(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{"a.go:1-5: x", "a.go:20-25: y"},
		{"a.go:1-5: x", "a.go:6-10: y"},
		{"a.go:10: x", "b.go:10: x"},
		{"a.go:10: x", "./a.go:10: x"},
	} {
		assertGroupedBlockers(t,
			[]reviewPartBlockers{partItems(1, pair[0]), partItems(2, pair[1])},
			"BLOCKING: "+pair[0], "BLOCKING: "+pair[1])
	}
}

func TestGroupReviewBlockersWithoutLocation(t *testing.T) {
	t.Parallel()
	for _, prefix := range unlocatedBlockerPrefixes {
		assertGroupedBlockers(t,
			[]reviewPartBlockers{partItems(1, prefix+"x"), partItems(2, prefix+"y")},
			"BLOCKING: "+prefix+"x", "BLOCKING: "+prefix+"y")
		assertGroupedBlockers(t,
			[]reviewPartBlockers{partItems(1, prefix+"x"), partItems(2, prefix+"x")},
			"BLOCKING: "+prefix+"x [partes 1, 2]")
	}
	assertGroupedBlockers(t,
		[]reviewPartBlockers{partItems(1, "`a.go:10`: x"), partItems(2, "**a.go:10**: x"), partItems(3, "a.go:10: x")},
		"BLOCKING: `a.go:10`: x", "BLOCKING: **a.go:10**: x", "BLOCKING: a.go:10: x")
}

func TestGroupReviewBlockersIdenticalText(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"a.go:10: x", "falta teste"} {
		assertGroupedBlockers(t,
			[]reviewPartBlockers{partItems(1, text), partItems(2), partItems(3, text, text)},
			"BLOCKING: "+text+" [partes 1, 3]")
	}
}

func TestGroupReviewBlockersSingleItem(t *testing.T) {
	t.Parallel()
	assertGroupedBlockers(t,
		[]reviewPartBlockers{{Part: 1, Items: []string{"Blocking:   a.go:1: x"}}},
		"Blocking:   a.go:1: x")
	assertGroupedBlockers(t,
		[]reviewPartBlockers{{Part: 1, Items: []string{"blocking: a.go:1: x", "BLOCKING: a.go:1: x"}}},
		"blocking: a.go:1: x")
}

func TestGroupReviewBlockersSamePart(t *testing.T) {
	t.Parallel()
	assertGroupedBlockers(t,
		[]reviewPartBlockers{partItems(2, "a.go:1-5: x", "a.go:3: y")},
		"BLOCKING: a.go:1-5: [parte 2] 2 descrições, responda a todas: (1) a.go:1-5: x (2) a.go:3: y")
}

func TestGroupReviewBlockersMixedInput(t *testing.T) {
	t.Parallel()
	parts := []reviewPartBlockers{
		partItems(1, "z.go:30: w", "falta teste", "a.go:10: x"),
		partItems(2, "b.go:1: único", "a.go:8-12: y"),
		partItems(3, "falta teste", "z.go:30: w", "z.go:31: vizinho", "a.go:10: x"),
	}
	want := []string{
		"BLOCKING: z.go:30: w [partes 1, 3]",
		"BLOCKING: falta teste [partes 1, 3]",
		"BLOCKING: a.go:8-12: [partes 1, 2, 3] 2 descrições, responda a todas: (1) a.go:10: x (2) a.go:8-12: y",
		"BLOCKING: b.go:1: único",
		"BLOCKING: z.go:31: vizinho",
	}
	for range 50 {
		assertGroupedBlockers(t, parts, want...)
	}

	joined := strings.Join(groupReviewBlockers(parts), "\n")
	if got := parseBlocking(joined); !slices.Equal(got, want) {
		t.Fatalf("parseBlocking sobre os grupos = %q; esperado %q", got, want)
	}
	for _, part := range parts {
		for _, item := range part.Items {
			if text := strings.TrimPrefix(item, "BLOCKING: "); !strings.Contains(joined, text) {
				t.Errorf("texto %q perdido na saída:\n%s", text, joined)
			}
		}
	}

	if got := groupReviewBlockers([]reviewPartBlockers{partItems(1), partItems(2)}); len(got) != 0 {
		t.Fatalf("entrada sem bloqueios gerou %q", got)
	}
}

func repeatedBlockerReviewerTail(failPart string) string {
	failBlock := ""
	if failPart != "" {
		failBlock = "if [ \"$part\" = \"" + failPart + "\" ] && [ ! -f \"$dir/fail-used\" ]; then\n  touch \"$dir/fail-used\"\n  exit 1\nfi\n"
	}
	return `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
part=$(basename "$target")
printf 'call\n' >> "$dir/calls-$part"
` + failBlock +
		`if [ "$part" = "review-part-1.md" ]; then printf 'BLOCKING: a/one.txt:1: primeiro problema\n' > "$target"; fi
if [ "$part" = "review-part-2.md" ]; then printf 'APROVADO\n' > "$target"; fi
if [ "$part" = "review-part-3.md" ]; then printf 'BLOCKING: a/one.txt:1: segundo problema\n' > "$target"; fi
`
}

func linesWithPrefix(text, prefix string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

func TestRunReviewByPartsGroupsRepeatedBlockers(t *testing.T) {
	t.Parallel()
	limit := 260
	p, run, _ := newReviewFixture(t, "run-review-blockers-parts", &limit, repeatedBlockerReviewerTail(""))
	diff := partReviewDiff()
	writeReviewWorkFile(t, run, "diff.patch", diff)

	final, err := callRunReview(t, p, run, "", 0)
	if err != nil {
		t.Fatalf("runReview: %v", err)
	}
	review := readReviewWorkFile(t, run, "review.md")
	if round := readReviewWorkFile(t, run, "review-round-0.md"); review != final || round != final {
		t.Fatalf("artefatos finais divergem\nfinal=%q\nreview=%q\nround=%q", final, review, round)
	}
	if got := parseBlocking(review); !slices.Equal(got, []string{groupedRepeatedBlocker}) {
		t.Fatalf("blockers = %q", got)
	}

	files := sortDiffFiles(parseDiffFiles(diff))
	coverage, err := renderCoverageTable(files, partitionReviewParts(files, limit))
	if err != nil {
		t.Fatal(err)
	}
	if want := assembleReviewFinal(groupedRepeatedBlocker, coverage); review != want {
		t.Fatalf("revisão final divergente\nobtido:\n%s\nesperado:\n%s", review, want)
	}
	for name, want := range map[string]string{
		"review-part-1.md": "BLOCKING: a/one.txt:1: primeiro problema\n",
		"review-part-2.md": "APROVADO\n",
		"review-part-3.md": "BLOCKING: a/one.txt:1: segundo problema\n",
	} {
		if got := readReviewWorkFile(t, run, name); got != want {
			t.Fatalf("%s = %q; esperado %q", name, got, want)
		}
	}
}

func TestReviewLoopCountsGroupedBlockers(t *testing.T) {
	t.Parallel()
	correctTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a resposta em: //p' | head -n 1)
printf 'FIXED: ajuste %s\n' "$(basename "$target")" > "$target"
printf '%s\n' '` + strings.Repeat("n", 200) + `' > a/one.txt
printf '%s\n' '` + strings.Repeat("n", 200) + `' > b/two.txt
printf '%s\n' '` + strings.Repeat("n", 200) + `' > c/three.txt
`
	p, cfg, run, state := reviewResumeFixture(t, "run-review-blockers-loop", 260, 1, repeatedBlockerReviewerTail(""), correctTail)
	writeThreePartWorktreeFiles(t, run)

	err := runReviewLoopOnce(t, p, run, run.stage("review"))
	if !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), "1 bloqueio(s) após 1 rodada(s)") {
		t.Fatalf("pausa inesperada: %v", err)
	}

	prompt := readReviewStateFile(t, state, "correct-prompt-1.txt")
	if got := linesWithPrefix(prompt, "- [B1] "); !slices.Equal(got, []string{"- [B1] " + groupedRepeatedBlocker}) {
		t.Fatalf("bloqueios no prompt da correção = %q", got)
	}
	events := reviewEventsNamed(t, cfg, run.ID, "review.blocking")
	if len(events) != 1 {
		t.Fatalf("review.blocking = %d; esperado 1: %+v", len(events), events)
	}
	if got, _ := events[0]["blocking"].([]any); len(got) != 1 || got[0] != groupedRepeatedBlocker {
		t.Fatalf("lista de review.blocking = %v", events[0]["blocking"])
	}
	events = reviewEventsNamed(t, cfg, run.ID, "correction.done")
	if len(events) != 1 || events[0]["blocking"] != float64(1) {
		t.Fatalf("correction.done inesperado: %+v", events)
	}
	if run.ReviewProgress == nil || !slices.Equal(run.ReviewProgress.Blockers, []string{groupedRepeatedBlocker}) {
		t.Fatalf("progresso persistido = %+v", run.ReviewProgress)
	}
	blockers := readReviewWorkFile(t, run, "review-blockers.md")
	if got := linesWithPrefix(blockers, "- BLOCKING:"); !slices.Equal(got, []string{"- " + groupedRepeatedBlocker}) {
		t.Fatalf("review-blockers.md inesperado:\n%s", blockers)
	}
}

func TestReviewResumeGroupsRepeatedBlockersLikeBaseline(t *testing.T) {
	t.Parallel()
	baseline, _, baselineRun, _ := reviewResumeFixture(t, "run-review-blockers-baseline", 260, 0, repeatedBlockerReviewerTail(""), "")
	writeThreePartWorktreeFiles(t, baselineRun)
	if err := runReviewLoopOnce(t, baseline, baselineRun, baselineRun.stage("review")); !errors.Is(err, ErrPaused) {
		t.Fatalf("baseline deveria pausar, err = %v", err)
	}

	p, cfg, run, _ := reviewResumeFixture(t, "run-review-blockers-interrupt", 260, 0, repeatedBlockerReviewerTail("review-part-3.md"), "")
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil || errors.Is(err, ErrPaused) {
		t.Fatalf("primeira execução deveria falhar na parte 3, err = %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); !errors.Is(err, ErrPaused) {
		t.Fatalf("retomada deveria pausar, err = %v", err)
	}
	if reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused"); len(reused) != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2: %+v", len(reused), reused)
	}

	for _, name := range []string{"review.md", "review-round-0.md"} {
		want := readReviewWorkFile(t, baselineRun, name)
		if got := readReviewWorkFile(t, loaded, name); got != want {
			t.Fatalf("%s divergente do baseline\nobtido:\n%s\nesperado:\n%s", name, got, want)
		}
		if got := parseBlocking(want); !slices.Equal(got, []string{groupedRepeatedBlocker}) {
			t.Fatalf("blockers em %s = %q", name, got)
		}
	}
}

func TestRunReviewSinglePassKeepsRepeatedBlockers(t *testing.T) {
	t.Parallel()
	tail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'BLOCKING: README.md:1: primeiro\nBLOCKING: README.md:1: segundo\n' > "$target"
`
	p, run, _ := newReviewFixture(t, "run-review-blockers-single", nil, tail)
	writeReviewWorkFile(t, run, "diff.patch", reviewDiffSection("README.md", "x"))

	final, err := callRunReview(t, p, run, "", 0)
	if err != nil {
		t.Fatalf("runReview: %v", err)
	}
	want := []string{"BLOCKING: README.md:1: primeiro", "BLOCKING: README.md:1: segundo"}
	if got := parseBlocking(final); !slices.Equal(got, want) {
		t.Fatalf("blockers = %q; esperado %q", got, want)
	}
}
