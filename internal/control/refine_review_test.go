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
	run.ReviewPending = &pipeline.ReviewPendingState{
		Blockers: []pipeline.ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: arquivo: falta dado", Status: pipeline.ReviewBlockerStatusPending}},
		Evidence: []pipeline.ReviewEvidenceRecord{{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", Content: "dado", Bytes: 4}},
	}
	run.Stages[indexOfStage("review")].Rounds = 2
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	worktreeCheckpoints := filepath.Join(run.Worktree, ".aiw-run", pipeline.ReviewCheckpointsFile)
	mirroredCheckpoints := filepath.Join(cfg.RunsDir(), run.ID, pipeline.ReviewCheckpointsFile)
	worktreeState := filepath.Join(run.Worktree, ".aiw-run", pipeline.ReviewStateFile)
	mirroredState := filepath.Join(cfg.RunsDir(), run.ID, pipeline.ReviewStateFile)
	worktreeMarker := filepath.Join(run.Worktree, ".aiw-run", pipeline.ReviewStateInvalidatedFile)
	mirroredMarker := filepath.Join(cfg.RunsDir(), run.ID, pipeline.ReviewStateInvalidatedFile)
	payload := []byte(`{"version":1,"entries":[]}`)
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{worktreeState, mirroredState} {
		if err := os.WriteFile(path, []byte(`{"version":1}`), 0o644); err != nil {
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
	foundState := false
	for _, artifact := range preview.Artifacts {
		if artifact == pipeline.ReviewCheckpointsFile {
			found = true
		}
		if artifact == pipeline.ReviewStateFile {
			foundState = true
		}
		if artifact == pipeline.ReviewStateInvalidatedFile {
			t.Fatalf("preview antes do refine não deveria listar marcador inexistente: %+v", preview.Artifacts)
		}
	}
	if !found {
		t.Fatalf("preview deveria listar %s: %+v", pipeline.ReviewCheckpointsFile, preview.Artifacts)
	}
	if !foundState {
		t.Fatalf("preview deveria listar %s: %+v", pipeline.ReviewStateFile, preview.Artifacts)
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
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints, worktreeState, mirroredState} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("preview removeu artefato %s: %v", path, err)
		}
	}
	for _, path := range []string{worktreeMarker, mirroredMarker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("preview não deveria criar marcador %s: %v", path, err)
		}
	}

	prepared, _, err := PrepareRefine(cfg, run.ID, "plan", "Ajuste o plano.")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ReviewProgress != nil {
		t.Fatalf("PrepareRefine não limpou ReviewProgress: %+v", prepared.ReviewProgress)
	}
	if prepared.ReviewPending != nil {
		t.Fatalf("PrepareRefine não limpou ReviewPending: %+v", prepared.ReviewPending)
	}
	if got := prepared.Stages[indexOfStage("review")].Rounds; got != 0 {
		t.Fatalf("Rounds do review = %d; esperado 0", got)
	}
	for _, path := range []string{worktreeCheckpoints, mirroredCheckpoints, worktreeState, mirroredState} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("PrepareRefine não removeu %s: %v", path, err)
		}
	}
	for _, path := range []string{worktreeMarker, mirroredMarker} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("PrepareRefine não criou marcador %s: %v", path, err)
		}
		if string(data) != "{\"reason\":\"refine\"}\n" {
			t.Fatalf("marcador %s = %q", path, data)
		}
	}
	afterPrepare, err := PreviewRefine(cfg, run.ID, "plan", "Ajuste o plano.")
	if err != nil {
		t.Fatal(err)
	}
	hasMarker := false
	for _, artifact := range afterPrepare.Artifacts {
		if artifact == pipeline.ReviewStateInvalidatedFile {
			hasMarker = true
		}
		if artifact == pipeline.ReviewStateFile || artifact == pipeline.ReviewCheckpointsFile {
			t.Fatalf("preview após refine não deveria listar artefato removido %s: %+v", artifact, afterPrepare.Artifacts)
		}
	}
	if !hasMarker {
		t.Fatalf("preview após refine deveria listar marcador: %+v", afterPrepare.Artifacts)
	}
	reloaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ReviewProgress != nil {
		t.Fatalf("run.json recarregado ainda tem ReviewProgress: %+v", reloaded.ReviewProgress)
	}
	if reloaded.ReviewPending != nil {
		t.Fatalf("run.json recarregado ainda tem ReviewPending: %+v", reloaded.ReviewPending)
	}
}
