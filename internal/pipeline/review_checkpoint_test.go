package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewPartDigestStableAndSensitive(t *testing.T) {
	t.Parallel()
	raw := map[string]string{
		"a/one.txt": strings.Repeat("x", 200) + "\n",
		"a/two.txt": strings.Repeat("y", 120) + "\n",
	}
	base := reviewPartDigest(raw, []string{"a/one.txt", "a/two.txt"})
	if got := reviewPartDigest(raw, []string{"a/two.txt", "a/one.txt"}); got != base {
		t.Fatalf("hash depende da ordem dos arquivos: %s != %s", got, base)
	}

	changed := map[string]string{
		"a/one.txt": strings.Repeat("x", 199) + "z\n",
		"a/two.txt": raw["a/two.txt"],
	}
	if got := reviewPartDigest(changed, []string{"a/one.txt", "a/two.txt"}); got == base {
		t.Fatal("hash não mudou com alteração de conteúdo no trecho cru")
	}

	if got := reviewPartDigest(raw, []string{"a/one.txt"}); got == base {
		t.Fatal("hash não mudou ao remover arquivo do conjunto")
	}
	if got := reviewPartDigest(raw, []string{"a/one.txt", "a/two.txt", "a/three.txt"}); got == base {
		t.Fatal("hash não mudou ao adicionar arquivo ao conjunto")
	}

	ambiguousA := reviewPartDigest(map[string]string{"a": "bc", "bc": "y"}, []string{"a", "bc"})
	ambiguousB := reviewPartDigest(map[string]string{"ab": "c", "bc": "y"}, []string{"ab", "bc"})
	if ambiguousA == ambiguousB {
		t.Fatal("codificação ambígua: caminhos diferentes colidiram")
	}
	boundaryA := reviewPartDigest(map[string]string{"a": "b\nc"}, []string{"a"})
	boundaryB := reviewPartDigest(map[string]string{"a": "b", "c": ""}, []string{"a", "c"})
	if boundaryA == boundaryB {
		t.Fatal("codificação ambígua: fronteiras de conteúdo colidiram")
	}
}

func TestReviewPartDigestRawDiffSectionsByPath(t *testing.T) {
	t.Parallel()
	sectionA1 := "diff --git a/a/one.txt b/a/one.txt\n--- a/a/one.txt\n+++ b/a/one.txt\n@@ -1 +1 @@\n-a\n+b\n"
	sectionA2 := "diff --git a/a/one.txt b/a/one.txt\n--- a/a/one.txt\n+++ b/a/one.txt\n@@ -2 +2 @@\n-c\n+d\n"
	sectionB := "diff --git a/b/two.txt b/b/two.txt\n--- a/b/two.txt\n+++ b/b/two.txt\n@@ -1 +1 @@\n-e\n+f\n"
	patch := sectionA1 + sectionB + sectionA2
	raw := diffRawSectionsByPath(patch)
	if raw["a/one.txt"] != sectionA1+sectionA2 {
		t.Fatalf("seção agregada de a/one.txt = %q", raw["a/one.txt"])
	}
	if raw["b/two.txt"] != sectionB {
		t.Fatalf("seção de b/two.txt = %q", raw["b/two.txt"])
	}

	fallback := "--- a/old.txt\n+++ b/old.txt\n@@ -1 +1 @@\n-a\n+b\n"
	rawFallback := diffRawSectionsByPath(fallback)
	if rawFallback["old.txt"] != fallback {
		t.Fatalf("fallback sem git header = %q", rawFallback["old.txt"])
	}
}

func TestReviewCheckpointStoreRoundTripPruneAndCorruption(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-review-checkpoint-store", DeliveryModeLocal)
	p := New(cfg)

	store := p.loadReviewCheckpoints(run)
	if len(store.Entries) != 0 {
		t.Fatalf("store deveria começar vazio: %+v", store)
	}
	putReviewCheckpoint(&store, 0, []string{"b/two.txt", "a/one.txt"}, "hash-a", "conteúdo A")
	putReviewCheckpoint(&store, 0, []string{"c/three.txt"}, "hash-b", "conteúdo B")
	if err := p.saveReviewCheckpoints(run, store); err != nil {
		t.Fatalf("saveReviewCheckpoints: %v", err)
	}

	loaded := p.loadReviewCheckpoints(run)
	content, ok := findReviewCheckpoint(loaded, 0, []string{"a/one.txt", "b/two.txt"}, "hash-a")
	if !ok || content != "conteúdo A" {
		t.Fatalf("checkpoint não encontrado após roundtrip: ok=%v content=%q", ok, content)
	}
	if _, ok := findReviewCheckpoint(loaded, 1, []string{"a/one.txt", "b/two.txt"}, "hash-a"); ok {
		t.Fatal("checkpoint não pode casar com rodada diferente")
	}
	if _, ok := findReviewCheckpoint(loaded, 0, []string{"a/one.txt"}, "hash-a"); ok {
		t.Fatal("checkpoint não pode casar com conjunto de arquivos diferente")
	}

	putReviewCheckpoint(&loaded, 0, []string{"a/one.txt", "b/two.txt"}, "hash-a", "conteúdo A atualizado")
	if err := p.saveReviewCheckpoints(run, loaded); err != nil {
		t.Fatalf("saveReviewCheckpoints update: %v", err)
	}
	reloaded := p.loadReviewCheckpoints(run)
	if len(reloaded.Entries) != 2 {
		t.Fatalf("entradas após update = %d; esperado 2", len(reloaded.Entries))
	}
	if content, ok := findReviewCheckpoint(reloaded, 0, []string{"a/one.txt", "b/two.txt"}, "hash-a"); !ok || content != "conteúdo A atualizado" {
		t.Fatalf("update não substituiu conteúdo: ok=%v content=%q", ok, content)
	}

	putReviewCheckpoint(&reloaded, 1, []string{"a/one.txt", "b/two.txt"}, "hash-a", "conteúdo rodada 1")
	if err := p.saveReviewCheckpoints(run, reloaded); err != nil {
		t.Fatalf("saveReviewCheckpoints prune: %v", err)
	}
	pruned := p.loadReviewCheckpoints(run)
	if len(pruned.Entries) != 1 || pruned.Entries[0].Round != 1 {
		t.Fatalf("entradas deveriam ser podadas para a rodada 1: %+v", pruned.Entries)
	}

	temps, err := filepath.Glob(filepath.Join(filepath.Dir(reviewCheckpointsPath(run)), "review-checkpoints-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("arquivos temporários residuais: %v", temps)
	}

	if err := os.WriteFile(reviewCheckpointsPath(run), []byte(`{"version":1,"entries":[{"round":0`), 0o644); err != nil {
		t.Fatal(err)
	}
	corrupt := p.loadReviewCheckpoints(run)
	if len(corrupt.Entries) != 0 {
		t.Fatalf("arquivo corrompido deveria virar cache miss: %+v", corrupt)
	}
}

func TestRunStateReviewProgressCompatibility(t *testing.T) {
	t.Parallel()
	run := &RunState{ID: "run-compat", Status: "paused"}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "review_progress") {
		t.Fatalf("run sem progresso não deveria conter review_progress: %s", data)
	}
	withParts := &RunState{ID: "run-parts", Status: "paused", ReviewProgress: &ReviewProgressState{Round: 1, Step: ReviewStepReview, Part: 2, Total: 5}}
	data, err = json.Marshal(withParts)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"review_progress":{"round":1,"step":"review","part":2,"total":5}`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("run com parte/total sem %s: %s", want, data)
		}
	}
	withoutParts := &RunState{ID: "run-no-parts", Status: "paused", ReviewProgress: &ReviewProgressState{Round: 1, Step: ReviewStepReview}}
	data, err = json.Marshal(withoutParts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"part"`) || strings.Contains(string(data), `"total"`) {
		t.Fatalf("part/total zerados deveriam ser omitidos: %s", data)
	}

	var legacy RunState
	if err := json.Unmarshal([]byte(`{"id":"run-legacy","status":"paused"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	progress := normalizedReviewProgress(&legacy)
	if progress.Round != 0 || progress.Step != ReviewStepReview || len(progress.Blockers) != 0 {
		t.Fatalf("progresso padrão = %+v", progress)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte(`{"id":"run-legacy","status":"paused","stages":[{"name":"review","status":"pending"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadRun(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatalf("loadRun legado: %v", err)
	}
	if loaded.ReviewProgress != nil {
		t.Fatalf("run legado deveria carregar sem progresso: %+v", loaded.ReviewProgress)
	}
	legacyProgressDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyProgressDir, "run.json"), []byte(`{"id":"run-legacy-progress","status":"paused","review_progress":{"round":1,"step":"review"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyProgress, err := loadRun(filepath.Join(legacyProgressDir, "run.json"))
	if err != nil {
		t.Fatalf("loadRun legado com progresso: %v", err)
	}
	if legacyProgress.ReviewProgress == nil || legacyProgress.ReviewProgress.Round != 1 ||
		legacyProgress.ReviewProgress.Step != ReviewStepReview || legacyProgress.ReviewProgress.Part != 0 || legacyProgress.ReviewProgress.Total != 0 {
		t.Fatalf("progresso legado carregado = %+v", legacyProgress.ReviewProgress)
	}
	if got := ReviewStageLabel(legacyProgress.ReviewProgress); got != "review#2" {
		t.Fatalf("label legado = %q; esperado review#2", got)
	}

	for _, tc := range []struct {
		name     string
		progress *ReviewProgressState
		want     ReviewProgressState
	}{
		{
			name:     "step vazio",
			progress: &ReviewProgressState{Round: 1},
			want:     ReviewProgressState{Round: 1, Step: ReviewStepReview},
		},
		{
			name:     "step inválido",
			progress: &ReviewProgressState{Round: 2, Step: "outro"},
			want:     ReviewProgressState{Round: 2, Step: ReviewStepReview},
		},
		{
			name:     "correct sem rodada",
			progress: &ReviewProgressState{Round: 0, Step: ReviewStepCorrect},
			want:     ReviewProgressState{Round: 0, Step: ReviewStepReview},
		},
		{
			name:     "tests sem rodada",
			progress: &ReviewProgressState{Round: 0, Step: ReviewStepTests},
			want:     ReviewProgressState{Round: 0, Step: ReviewStepReview},
		},
		{
			name:     "blockers copiados",
			progress: &ReviewProgressState{Round: 1, Step: ReviewStepCorrect, Blockers: []string{"BLOCKING: a"}},
			want:     ReviewProgressState{Round: 1, Step: ReviewStepCorrect, Blockers: []string{"BLOCKING: a"}},
		},
		{
			name:     "parte e total válidos",
			progress: &ReviewProgressState{Round: 1, Step: ReviewStepReview, Part: 2, Total: 5},
			want:     ReviewProgressState{Round: 1, Step: ReviewStepReview, Part: 2, Total: 5},
		},
		{
			name:     "parte sem total zera ambos",
			progress: &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 3},
			want:     ReviewProgressState{Round: 0, Step: ReviewStepReview},
		},
		{
			name:     "total sem parte zera ambos",
			progress: &ReviewProgressState{Round: 0, Step: ReviewStepReview, Total: 7},
			want:     ReviewProgressState{Round: 0, Step: ReviewStepReview},
		},
		{
			name:     "parte e total zerados em correct",
			progress: &ReviewProgressState{Round: 1, Step: ReviewStepCorrect, Part: 2, Total: 5},
			want:     ReviewProgressState{Round: 1, Step: ReviewStepCorrect},
		},
		{
			name:     "rodada negativa",
			progress: &ReviewProgressState{Round: -1, Step: ReviewStepReview, Part: 2, Total: 5},
			want:     ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 2, Total: 5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizedReviewProgress(&RunState{ReviewProgress: tc.progress})
			if got.Round != tc.want.Round || got.Step != tc.want.Step || strings.Join(got.Blockers, "|") != strings.Join(tc.want.Blockers, "|") {
				t.Fatalf("progresso normalizado = %+v; esperado %+v", got, tc.want)
			}
		})
	}
}
