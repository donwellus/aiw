package control

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
)

func TestPreviewAndPrepareRefineClearReviewProgressAndCheckpoints(t *testing.T) {
	cfg, run := refineRun(t, "paused", "architect", map[string]string{
		"intake": "done", "requirements": "done", "architect": "gated",
	}, map[string]string{"intake": "approved", "spec": "approved", "plan": "escalated"})
	run.ReviewProgress = &pipeline.ReviewProgressState{
		Round:    1,
		Step:     pipeline.ReviewStepCorrect,
		Blockers: []string{"BLOCKING: arquivo: corrigir"},
	}
	run.Stages[indexOfStage("review")].Rounds = 2
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	worktreeCheckpoints := filepath.Join(run.Worktree, ".aiw-run", pipeline.ReviewCheckpointsFile)
	mirroredCheckpoints := filepath.Join(cfg.RunsDir(), run.ID, pipeline.ReviewCheckpointsFile)
	payload := []byte(`{"version":1,"entries":[]}`)
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}

	preview, err := PreviewRefine(cfg, run.ID, "plan", "Ajuste o plano.")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, artifact := range preview.Artifacts {
		if artifact == pipeline.ReviewCheckpointsFile {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview deveria listar %s: %+v", pipeline.ReviewCheckpointsFile, preview.Artifacts)
	}
	if preview.PreviewID == "" {
		t.Fatal("preview sem PreviewID")
	}
	after, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("preview alterou run.json")
	}
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("preview removeu checkpoint %s: %v", path, err)
		}
	}

	prepared, _, err := PrepareRefine(cfg, run.ID, "plan", "Ajuste o plano.")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ReviewProgress != nil {
		t.Fatalf("PrepareRefine não limpou ReviewProgress: %+v", prepared.ReviewProgress)
	}
	if got := prepared.Stages[indexOfStage("review")].Rounds; got != 0 {
		t.Fatalf("Rounds do review = %d; esperado 0", got)
	}
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("PrepareRefine não removeu checkpoint %s: %v", path, err)
		}
	}
	reloaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ReviewProgress != nil {
		t.Fatalf("run.json recarregado ainda tem ReviewProgress: %+v", reloaded.ReviewProgress)
	}
}
